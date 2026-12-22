# 資格情報の出どころと更新

ゲートウェイがリクエストに付ける資格情報の値を、ホストのどこから得て、どう新しく保つかの設計。

## 3 つの部分

資格情報は次の 3 つに分けて扱う。

| | 何か | どこで | この文書 |
| --- | --- | --- | --- |
| 1. 出どころ | 値と期限をどこから得るか、どう更新するか | ホスト | 対象 |
| 2. 付け方 | ゲートウェイが値をリクエストのどこに付けるか | ゲートウェイ VM | `policy.Kind`（bearer、basic、header、header-and-bearer）のまま変えない |
| 3. 代わりの値 | サンドボックスの中のツールに、ログイン済みだと思わせるために渡すもの | エージェント VM | 対象外。ツールごとに作る |

値そのものはホストとゲートウェイ VM にだけあり、エージェント VM には入らない。

## 出どころ

出どころは `host/credential` の `Source` で表す。

```go
// Value は資格情報の値と、その期限。
type Value struct {
	Secret  string
	Issued  time.Time
	Expires time.Time // 期限がなければゼロ
}

// Source は資格情報の値の出どころ。
type Source interface {
	// Get は更新の時期がまだ来ていない値を返す。refused が "" でなければ、
	// それは相手に拒まれた値で、Get はそれを返さない。
	Get(ctx context.Context, refused string) (Value, error)
}
```

`Get` の約束:

- 同じ値を返してよいのは、更新の時期（後述の `RenewAt`）がまだ来ておらず、`refused` でもないとき。
- 新しい値を得られなければエラーを返す。拒まれた値を返したり、空の値を返したりはしない。
- clam のプロセスはサンドボックスごとに別なので、同じ出どころを複数のプロセスが同時に使う。1 回しか使えないもの（OAuth の refresh token など）を守る排他は、出どころが自分で持つ。

出どころの種類:

| 種類 | 値の出どころ | 更新 | 実装 |
| --- | --- | --- | --- |
| 固定 | clam の環境変数、なければキーチェーン（`credential.Keys`） | しない | `credential.Static` |
| clam の OAuth | キーチェーンに置いたトークン。refresh token で更新し、だめならブラウザで承認 | する | `oauth.Keeper` |
| ホストのコマンド | ホストで動かすコマンドの出力 | する | Claude Code の apiKeyHelper と API ゲートウェイのトークンのコマンド（`claude.Helper`）、`git credential fill`（`credential.GitCredential`） |

固定の値は拒まれても新しくならないので、`Get` に `refused` として自分の値を渡されたらエラーを返す。

## 更新と、ゲートウェイへの受け渡し

更新する出どころを持つ資格情報は、サンドボックスが動いている間 `credential.Renewer` が新しく保つ。

- 期限のある値は `RenewAt` に更新する。期限の `Ahead` 前、または発行から期限までの半分のうち、早い方。`Ahead` が 0 なら期限ちょうど。前の更新で得た値が、得た時にもう更新の時期だったなら、その更新から `Apart` は空ける（期限の過ぎた値を返し続ける出どころでも、続けて呼ばない）。
- 決まった時間ごとに更新する出どころ（apiKeyHelper）は、`Get` が返す値の期限を「今 + その時間」にし、`Ahead` を 0 にする。出どころが期限を知っていれば（OAuth、git の `password_expiry_utc`）それを使う。
- ゲートウェイから「拒まれた」と聞いたら、すぐ `Get(ctx, 拒まれた値)` で更新する。続けて聞いたら、前の更新から `Apart` 空ける。応じるのは、最後に渡した値が拒まれた時だけ。置き換える前の値が拒まれたのなら、いつ聞いても何もしない。
- ゲートウェイに「拒まれた」ものを尋ねるのは、`Holds` の `Renewed`（401 を待たせる資格情報）が 1 つでもある時だけ。
- 更新に失敗したら、`Retry`（0 なら `Apart`）後にもう一度試す。それまでは前の値のまま。拒まれて始めた更新は、`Apart` 後に、成功するまで拒まれたものとして試す。
- 値を得たら、毎回ゲートウェイに渡す。渡せなかったら、更新の失敗として扱う。
- 失敗は `Failed` に伝える。続けての失敗かどうかも伝えるので、毎回言うか最初だけ言うかは使う側が決める。
- 時間は壁時計で測る。Mac が眠っている間も進むので、起きたときに期限が過ぎていればすぐ更新する。

ゲートウェイとのやりとりは `credential.Renew` が、サンドボックス 1 つにつき 1 本で受け持つ。

- 更新されるすべての資格情報（`credential.Renewed`。資格情報の名前、`Renewer`、最初の値）をまとめて受け取る。どれも `sandbox.Spec.Renew` に入れ（apiKeyHelper の鍵も）、`clam` はサンドボックスが動き出したら `credential.Renew` を 1 本動かす。拒まれた名前を聞くのはこの 1 本だけなので、出どころの種類が増えても 1 本のまま。
- 新しい値は制御ストリームで渡す（`sandbox.GiveSecret`）。ゲートウェイは受け取りを監査の記録に残してから使う。残せなければ使わない（`docs/audit-log.md`）。
- 拒まれた名前を聞く（`sandbox.Refused`）。ゲートウェイが言うのは名前と、拒まれた値がその名前で何番目に受け取った値か（`ControlReply.Given`）だけ。番号は値が変わった時だけ増え、同じ値をもう一度渡しても変わらない。番号はホストが渡したものを数えたもので、秘密でもエージェントの言ったことでもない。ゲートウェイは、もう置き換えられた値の拒否は言わない。渡すたびにゲートウェイは番号を返すので、ホストは最後に渡した値の拒否かどうかがわかる。ホストはそのサンドボックスに渡した資格情報の名前にだけ応じる。知らない名前は 1 度だけログに書き、何もしない。聞くのは 1 秒に 1 回まで。

ゲートウェイとのやりとりは `credential.Gateway` で受け、ホストでは `sandbox.Secrets` がそれを実装する。`host/credential` は VM やプロトコルを知らない。

## 401 で待たせるのは誰か

判定: 資格情報に `holdSeconds` があれば、その資格情報を付けた rule のリクエストは、相手が 401 を返したときに待たせる。rule の種類は問わない。

- 待たせる間に、資格情報の名前をホストに伝え、新しい値が来たら送り直す。送るたびに `decision` を記録する。送り主が先に去れば送り直さない。
- `holdSeconds` はホストだけが付ける。付けるのは、更新する出どころを持ち、`credential.Renew` に渡す資格情報のうち、拒まれたら更新すると決めたものだけ。clam.json の `credentials` には書けない（書けば設定の読み込みで拒む）。直らない値でリクエストを待たせても、時間が過ぎるだけだから。
- 長さは出どころが更新にかかる時間で決める。ユーザーがブラウザで承認する OAuth は 240 秒（`mcp.HoldSeconds`）。git の helper もブラウザを開くことがあるので 240 秒（`gitrepo.HoldSeconds`）。
- grant で通るリクエストには資格情報が付かないので、待たない。

時間内に新しい値が来なかったときの答え:

| rule | 答え |
| --- | --- |
| `mcp` | 今と同じ。`tools/call` にはツールのエラー、他の JSON-RPC にはそのエラー、それ以外は 502。どれも「ホストで更新中で、ブラウザでの承認が要るかもしれない」と言う |
| それ以外 | 503 と、同じ意味の文 |

どちらも 401 は返さない。MCP クライアントは 401 を受けると自分でサインインを始め、サーバーの `/.well-known/oauth-*` を探して自分を登録しようとする。git などは 401 を受けると、サンドボックスの中の credential helper やプロンプトに頼る。どちらも本物の値を持たないので、ホストに任せる方が正しい。

`mcp` rule が 401 を送り主に返さないこと自体（待たせない資格情報でも）は、この判定とは別で、今のまま。

### Claude API の鍵は待たせない

apiKeyHelper の鍵（`clam-anthropic`）には `holdSeconds` を付けない。401 は今と同じく Claude Code に返る。

- 鍵は決まった時間ごとに更新されるので、拒まれた鍵もその時間のうちに替わる。
- 拒まれたら更新して送り直す方が早いが、1 分かかりうるコマンドの間、モデルへのリクエストを止めることになる。変えるなら別に決める。

## MCP の OAuth の当てはめ

| 枠組み | MCP の OAuth |
| --- | --- |
| `Source` | `oauth.Keeper`。`Get(ctx, refused)` は今の更新（キーチェーンのトークン → refresh → ブラウザ）。プロセス間の排他はファイルロック |
| `Value` | `oauth.Token` の値・発行・期限 |
| `Renewer` | `Keeper.Renewer` が返す。`Ahead`、`Apart` は `oauth.Ahead`、`oauth.Apart` |
| `Renewed` | OAuth を使う MCP サーバーごとに 1 つ。名前は `mcp-<サーバー名>`。`Holds` |
| `Renew` | `mcp.Renewing` が MCP サーバーの一覧を `Renewed` に直し、サンドボックスの `credential.Renew` に渡す |
| 付け方 | bearer、または clam.json の `header` |
| `holdSeconds` | `mcp.HoldSeconds`（240） |

## apiKeyHelper の当てはめ

| 枠組み | apiKeyHelper |
| --- | --- |
| `Source` | `claude.Helper`。`Get` はコマンドを自分のセッション（Setsid）で動かし、1 分で切る。サンドボックスの端末に触れない |
| 最初の値 | `Helper.First`。サンドボックスを作る前に、stderr をユーザーに見せて動かす（サインインの案内が届くように） |
| `Value` | 鍵。期限は得た時刻 + TTL（clam.json の `claude.provider.key.ttlMs`、なければ `CLAUDE_CODE_API_KEY_HELPER_TTL_MS`、既定 5 分。1 秒未満は 1 秒） |
| `Renewer` | `Ahead` 0、`Retry` は TTL と 30 秒の短い方。失敗は続けての最初の 1 回だけログに書く |
| `Renewed` | `anthropic.Renewed`。名前は `clam-anthropic`。最初の値の期限は、サンドボックスが動き出した時刻 + TTL |
| 付け方 | header-and-bearer |
| `holdSeconds` | なし |

コマンドを選ぶ順（`-key-helper`、`ANTHROPIC_API_KEY` があればなし、managed-settings.json、`~/.claude/settings.json`。プロジェクトの設定は読まない）は `claude.KeyHelper` のまま。clam.json の `claude.provider.key` があれば、`-key-helper` の次にそれだけを使う。`{"from": "apiKeyHelper"}` は `ANTHROPIC_API_KEY` があっても `claude.SettingsHelper` で設定の apiKeyHelper を、`{"from": "command"}` は `claude.Command` でそのコマンドを動かす。

## `repo` と `git-credential` の出どころ

`repo` は GitHub と GitLab のどちらのリポジトリにも、社内のホストにも届く。

### `repo` の形

clam.json の `repo`:

| 項目 | 意味 |
| --- | --- |
| `host` | リポジトリのホスト。既定は `github.com`。`kind` が `gitlab` なら `gitlab.com` |
| `kind` | `github` か `gitlab`。ホストが `github.com` か `gitlab.com` なら省ける。それ以外のホストでは要る |
| `token` | トークンの出どころ。下の表 |

`kind` が決めること（`gitrepo.Kind`。`host/provider/github` と `host/provider/gitlab` が持つ）:

| | github | gitlab |
| --- | --- | --- |
| basic の利用者名 | `x-access-token` | `oauth2` |
| `-repo` の形 | `owner/name` | `group/name`、`group/sub/name` |
| 環境変数（kind の公開ホストのリポジトリだけ） | `GITHUB_TOKEN` | `GITLAB_TOKEN`（gitlab.com の REST API と同じ変数） |
| キーチェーンの名前 | `github owner/name` | `gitlab group/name` |

キーチェーンの名前は、ホストが kind の公開ホスト（`github.com`、`gitlab.com`）でなければ、名前の前にホストと空白が付く（`gitlab git.corp.example group/name`）。名前には空白がないので、`gitlab.com` の `git.corp.example/group/name` という入れ子のグループとは別の名前になる。リポジトリごとに 1 つ。ほかのホストのリポジトリは環境変数を読まない。`GITHUB_TOKEN` や `GITLAB_TOKEN` は公開ホストのトークンなので、社内のホストに送らない。社内のホストのトークンはキーチェーンか、`token.fromEnv` で名指した変数から取る。

clone と push のスクリプトと rule は `host/provider/gitrepo` が両方の kind に共通で持つ。資格情報の名前は `clam-github` と `clam-gitlab-git`（gitlab.com の REST API の `clam-gitlab` とは別）。

`token` の出どころ:

| `token` | 出どころ | 更新 |
| --- | --- | --- |
| なし、または `{"from": "keychain"}` | kind の環境変数、なければキーチェーン、なければ push するときだけ聞く（`credential.Keys`） | しない |
| `{"fromEnv": "VAR"}` | clam の環境変数 `VAR` | しない |
| `{"from": "git-credential"}` | ホストの `git credential fill` | 期限があればする |

`clam run`、`clam claude`、`clam agy` のどれも同じ順で探す。

### `git-credential` の出どころ

`credential.GitCredential`。ホストの `git credential fill` が返すトークンを使う。gh、glab、osxkeychain、社内の helper など、ユーザーが git に設定したものがそのまま使える。明示して選んだときだけ使う。

- 入力は `protocol=https`、`host=<host>`、`path=<name>.git`。git は `credential.useHttpPath` がなければ `path` を helper に渡さない。
- 出力の `password` が値、`password_expiry_utc` があれば期限。`username` は `reject` のときに渡すだけで、付け方は kind の利用者名。
- `/` で動かし、`GIT_DIR`、`GIT_WORK_TREE`、`GIT_COMMON_DIR` を外す。リポジトリの中で動かさないので、リポジトリ自身の設定が helper を足すことはない。ユーザーとシステムの git 設定は読む。
- `GIT_TERMINAL_PROMPT=0` で動かし、端末でパスワードを聞かせない。helper がブラウザを開くのと、ユーザーが設定した askpass のプログラムが窓で聞くのは構わない。
- 最初の `fill` はサンドボックスを作る前に動かし、stderr をユーザーに見せる。後の `fill` と `reject` は自分のセッション（Setsid）で動かし、1 分で切る。サンドボックスの端末に触れない。
- `Get(ctx, refused)` は、拒まれた値を `git credential reject` で helper に伝えてから、もう一度 `fill` する。同じ値が返ればエラー。
- `approve` は呼ばない。ホストは送った結果を知らない。
- ホストごとにファイルロックを取り、同じホストの `fill` と `reject` を clam のプロセス間で 1 つずつにする。

更新するかは、最初の `fill` で決める。

- `password_expiry_utc` があれば、`Renewer`（`Ahead` 5 分、`Apart` 1 分。`gitrepo.Ahead`、`gitrepo.Apart`）で期限の前に新しくし、資格情報に `holdSeconds` 240（`gitrepo.HoldSeconds`）を付ける。401 は他の更新する資格情報と同じく待たせ、その間に `reject` と `fill` をする。
- なければ、サンドボックスの始めに 1 度取るだけ。更新も、401 で待たせることもしない。

helper が返すトークンは、このリポジトリより広く使えることが多い（gh や glab のトークンはアカウントのすべてのリポジトリに届く）。それでもゲートウェイは、このリポジトリの fetch と push の rule にしか付けない。

### 私的アドレスにあるホスト

社内の GitLab は、Mac から VPN などでしか届かない私的アドレスにあることがある。そのホストは clam.json の `privateHosts` に書く（`docs/private-hosts.md`）。`repo.host` を書いただけでは、私的アドレスには届かない。

## 対象外

- gcloud: ツールはエージェントの中のメタデータサーバーから代わりの値を得る（`guest/agent/googlecloud`）。ホストのトークンは、ひとつの値をすべての API の資格情報へ決まった周期で渡すので、`credential.Renew` ではなく `sandbox.Spec.Keep` で渡す（`host/provider/googlecloud`）。`Keep` に渡るのは秘密をゲートウェイに渡す関数だけで、拒まれたものは尋ねられない。
- AWS: SigV4 はリクエストごとに署名するので、値を付けるだけでは済まない。
- 3 の代わりの値（ツールに渡すもの）。
