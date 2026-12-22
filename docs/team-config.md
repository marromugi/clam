# チームで clam.json を持つ

チームが clam.json をリポジトリに置き、メンバーそれぞれが自分の資格情報を用意するための設計。次の 4 つを決める。

- 何をリポジトリに置き、何を各自が持つか
- 資格情報を 1 つずつ用意するコマンド（`clam login`）
- clam.json が変わったときの承認（`clam approve`）
- clam が clam.json をどこから読むか

clam.json の各フィールドは `docs/config.md`、資格情報の出どころは `docs/credential-sources.md`、`clam claude` の provider と managed settings は `docs/claude-harness.md`（ブランチ `claude/claude-harness-design-fd994d`。まだ main にない）に従う。

## 分け方

| | 置き場所 | 変え方 | 中身 |
| --- | --- | --- | --- |
| clam.json | リポジトリ | PR | 届く先と許すこと: MCP サーバー、呼んでよいツール、rule、preset、provider、managed settings のファイル、私的アドレスのホスト。資格情報は出どころ（`fromEnv` の変数名、`from`）だけ |
| 資格情報の値 | 各自の macOS キーチェーン、または各自の環境変数 | `clam login`、`clam logout`、シェル | トークン、鍵、OAuth のトークン |
| 承認の記録 | 各自のホストの `~/Library/Application Support/clam/approved/` | `clam approve` | 各自が最後に承認した clam.json の中身 |

- clam.json を書き換えるコマンドは作らない（`clam mcp add` などはない）。clam.json はエディタで書き、PR で変える。
- clam.json に値は書けない。値の入るフィールドがない（`docs/config.md`）。

## コマンド

```
clam login mcp <server>        [-config file | -dir folder]
clam login repo <owner/name>   [-config file | -dir folder]
clam login credential <name>   [-config file | -dir folder]
clam login provider claude|agy
clam login tool glab|gcloud
clam login status [-config file | -dir folder | -repo name] [claude|agy|run]
clam logout mcp|repo|credential|provider|tool <name> [-config file | -dir folder]
clam approve [-config file | -dir folder | -repo name]
```

- 素の `clam login` は使い方を出し、`clam login status` を勧めて、失敗で終わる。何も読まず、何も変えない。
- `status` は種類の名前に使わない。種類を足すときも `status` は取らない。
- `-config`、`-dir`、`-repo` は `clam run` や `clam claude` と同じ意味で、同じ clam.json を選ぶ（「clam.json の場所」）。`clam claude -dir ~/src/app` で使う資格情報は `clam login status -dir ~/src/app` で確かめる。
- clam.json を読む `clam login` は、使う clam.json のパスを最初に 1 行出す。
- 出力とエラーは英語（clam のほかの出力と同じ）。下の例は意味を日本語で書いたもの。

### 例

新しいメンバーが、チームのリポジトリで初めて使うとき。

```
$ cd ~/src/app
$ clam login status -repo acme/app
clam.json: /Users/me/src/app/clam.json（まだ承認していない: clam approve -config /Users/me/src/app/clam.json）

種類        名前        状態         足りなければ
provider    claude      ない         clam login provider claude
repo        acme/app    ない         clam login repo acme/app
mcp         linear      ない         clam login mcp linear
mcp         docs        ない         export DOCS_MCP_TOKEN=…（または clam login mcp docs）
credential  tracker     ない         clam login credential tracker
$ clam login provider claude
$ clam login repo acme/app
$ clam login mcp linear
$ clam approve -config /Users/me/src/app/clam.json
$ clam claude -repo acme/app
```

## `clam login`

どの種類も、使うときに clam が値を探す順（`credential.Keys` など、`docs/credential-sources.md` の出どころ）をそのまま使う。`clam login` は、その順で今使える値があるかを確かめ、なければ用意する。値が環境変数から来るときは何も保存せず、その変数の名前を言う。

### 種類と出どころ

| 種類 | 名前 | clam.json のどこ | 出どころ | `clam login` がすること |
| --- | --- | --- | --- | --- |
| `mcp` | サーバーの名前 | `mcpServers.<name>`（http） | `oauth` | ブラウザで承認し、トークンをキーチェーンに置く |
| | | | `token.fromEnv` | 変数があれば使えると言う。なければ聞いてキーチェーンに置く |
| | | | `token`（`fromEnv` なし） | 聞いてキーチェーンに置く |
| `repo` | `owner/name` | `repo` | なし、`{"from": "keychain"}` | kind の環境変数があれば使えると言う。なければ聞いてキーチェーンに置く |
| | | | `{"fromEnv": "VAR"}` | `VAR` があれば使えると言う。なければ `VAR` を設定するよう言う |
| | | | `{"from": "git-credential"}` | `git credential fill` を 1 度動かす。clam は何も置かない |
| `credential` | 資格情報の名前 | `credentials`、stdio の MCP サーバーの `credentials` | `fromEnv` なし | 聞いてキーチェーンに置く |
| | | | `fromEnv` | 変数があれば使えると言う。なければ変数を設定するよう言う |
| `provider` | `claude` | `claude.provider` | `anthropic` | 鍵を選ぶ順で探す。どれもなければ、API キーか `claude setup-token` のトークンかを聞いて置く |
| | | | `gateway` | `token` の出どころで、上の `repo` と同じ |
| `provider` | `agy` | なし | Gemini の API キー | 環境変数があれば使えると言う。なければ聞いて置く |
| `tool` | `glab` | `tools` | GitLab のトークン（`GITLAB_TOKEN`、キーチェーンの `gitlab`） | 環境変数があれば使えると言う。なければ聞いて置く |
| | `gcloud` | `tools` | この Mac の gcloud のアカウント | gcloud のアカウントとトークンを 1 度得る。clam は何も置かない |

`provider claude` の `gateway` は、clam.json に `claude.provider` が入るときに足す（`docs/claude-harness.md`）。それまでは `anthropic` だけ。

provider の `vertex` は後に回す（`docs/claude-harness.md`）。入れるときは、`gcloud` があるかを見て `gcloud auth print-access-token` を 1 度動かし、何も置かない、という手順にする。

### `clam login mcp <server>`

1. clam.json を読む。値の解決はしない（「clam.json の読み方」）。
2. `mcpServers` に `<server>` の http サーバーがなければ、ある名前を並べて失敗。stdio のサーバーなら、`credentials` の変数の名前を言って失敗。
3. サーバーの URL を 1 行出す。
4. `oauth` のとき:
   1. `oauth.clientSecret` があり、その変数がなければ、キーチェーンにあるかを見る。なければ聞いてキーチェーンに置く。
   2. `oauth.Keeper.Login` でブラウザを開き、承認を待つ。トークンはキーチェーンに置く。名前に URL とクライアントが入るので（`oauth.Keeper.key`）、同じ名前の別のサーバーには使われない。
   3. すでに使えるトークンがあっても、承認し直す。別のアカウントに替えるのに使える。
5. `token` のとき:
   1. `token.fromEnv` の変数があれば、「`$VAR` から使う。何も置かない」と言って終わる。
   2. なければ値を聞き、キーチェーンに置く。`fromEnv` があれば、その変数が先に使われることも言う。
6. どちらもなければ（トークンを取らないサーバー）、要らないと言って終わる。

MCP サーバーの固定のトークンとクライアントの secret のキーチェーンの名前に、URL のホストを入れる（`mcp <server> <host>`、`mcp-client <server> <host>`）。別のリポジトリの clam.json が同じ名前で別の URL を書いても、そのトークンは渡らない。今の名前（`mcp-<server>`）で置いたものは読まない。`clam login mcp` でもう一度置く。

### `clam login repo <owner/name>`

1. clam.json の `repo` から kind、ホスト、`token` の出どころを決める。`repo` がなければ github と `github.com`。
2. 名前の形を kind で確かめる（`gitrepo.Repo.ValidName`）。
3. ホストと名前を 1 行出す。
4. `token` で分ける。
   - キーチェーン: kind の環境変数（`GITHUB_TOKEN`、`GITLAB_TOKEN`）があれば使えると言う。なければ聞いて、`gitrepo.Repo.Key` の名前で置く。
   - `fromEnv`: 変数があれば使えると言う。なければ「`export VAR=…` を設定する」と言って失敗。何も置かない。
   - `git-credential`: `git credential fill` を、サンドボックスを始める前と同じ形で 1 度動かす（`/` で動かし、stderr を見せる。helper がブラウザを開いてよい）。値が返れば使えると言い、期限があれば出す。値は捨てる。

### `clam login credential <name>`

`credentials` の `fromEnv` は省けるようにする。省けばキーチェーンから読み、`fromEnv` があればその変数から読む。ほかの出どころと同じく、キーチェーンが既定。

1. clam.json の `credentials` と、stdio の MCP サーバーの `credentials` から `<name>` を探す。なければ、ある名前を並べて失敗。資格情報の名前はサンドボックスの中で重複しないので、1 つに決まる。
2. 名前、ホスト、付け方を 1 行出す。
3. `fromEnv` があれば、変数があれば使えると言い、なければ「`export VAR=…` を設定する」と言って失敗。何も置かない。
4. `fromEnv` がなければ値を聞き、キーチェーンに `credential <name> <host>` で置く。ホストが名前に入るので、別のリポジトリの clam.json が同じ名前で別のホストを書いても、値は渡らない。部分は空白で区切る（リポジトリの名前と同じ、`docs/credential-sources.md`）。名前に空白があるか、キーチェーンが持てない文字（英数字、空白、`. _ / -` 以外）が名前かホストにあれば、clam.json の読み込みで失敗し、`fromEnv` を書くよう言う。値を聞く前に止まる。

サンドボックスを始めるときは、`fromEnv` がなければキーチェーンを見て、なければ今の他の出どころと同じく端末で聞く（`credential.Keys`）。

### `clam login provider claude`

clam.json の `claude.provider` で分ける。なければ `anthropic`。

- `anthropic` で `key` があるとき、その出どころだけを見る。
  - `apiKeyHelper`: managed settings と `~/.claude/settings.json` の apiKeyHelper を `claude.Helper.First` で 1 度動かし、stderr を見せ、値は捨てる。なければ失敗する。
  - `command`: 動かさない。承認前の clam.json から来たコマンドかもしれないため。サンドボックスを始める時に動くと言う。
  - `keychain`: 下の 3 と同じ。環境変数は見ない。
  - `env`: `ANTHROPIC_API_KEY` か `CLAUDE_CODE_OAUTH_TOKEN` があれば、どれを使うかを言う。なければ失敗する。
- `anthropic` で `key` がないとき
  1. `clam claude` が鍵を選ぶ順（`-key-helper` を除く: `ANTHROPIC_API_KEY`、managed settings と `~/.claude/settings.json` の apiKeyHelper、`CLAUDE_CODE_OAUTH_TOKEN`、キーチェーンの `anthropic` と `claude-subscription`）で探す。
  2. 見つかれば、どれを使うかを言って終わる。apiKeyHelper なら `claude.Helper.First` で 1 度動かし、stderr を見せる。
  3. どれもなければ、API キーか、`claude setup-token` のトークンかを聞く。選んだ方をキーチェーンに置く。
- `gateway`
  1. `baseUrl` を 1 行出す。
  2. `token` の出どころで `repo` と同じように分ける。キーチェーンなら名前は `claude-gateway <host>`。`command` なら動かさず、サンドボックスを始める時に動くと言う。

### `clam login provider agy`

`GEMINI_API_KEY` があれば使えると言う。なければ聞いて、キーチェーンの `gemini` に置く。clam.json は読まない。

## `clam login status`

clam.json が要るすべての資格情報について、使えるかを並べる。何も変えない。ブラウザも開かず、ホストのコマンドも動かさない。

- 最初の行は、使う clam.json のパスと承認の状態（承認済み、承認後に変わった、まだ承認していない、clam.json なし）。承認が要れば `clam approve …` の形で出す。
- 並べるもの:
  - `provider`: 最後の引数のハーネスのもの（既定は `claude`、`run` なら出さない）。
  - `repo`: `-repo` があるときだけ。
  - `mcp`: http の MCP サーバーのうち、`oauth` か `token` のあるもの。
  - `credential`: `credentials` と stdio の MCP サーバーの `credentials`。`fromEnv` がなければ `clam login credential <name>` を、あれば変数の名前を勧める。
  - `tool`: `tools` の `glab` と `gcloud`。
- 状態:

| 状態 | 意味 |
| --- | --- |
| `ready` | 値がある。どこから来るかも出す（`$VAR`、キーチェーン）。OAuth なら期限と refresh token の有無 |
| `missing` | 値がない。足りなければの欄に、打つコマンドそのものを出す |
| `not checked` | コマンドで得る出どころ（git-credential、apiKeyHelper、`tool gcloud`、gateway の `command`、`claude.provider.key` の `command`）。`git` と `gcloud` は `PATH` にあるかだけを見て、なければ `missing`。apiKeyHelper はシェルの 1 行なので見ない。`key` が `apiKeyHelper` で設定に apiKeyHelper がなければ `missing`。確かめるには `clam login …` |

- `missing` があれば失敗の終了コードで終わる。`not checked` は失敗にしない。
- 値は出さない。長さも、先頭の数文字も出さない。

## `clam logout`

`clam logout <kind> <name>` は、`clam login` がキーチェーンに置いたものを消す。

| 種類 | 消すもの |
| --- | --- |
| `mcp` | OAuth のトークンとクライアント登録（URL とクライアントで決まる名前のもの）、固定のトークン、クライアントの secret |
| `repo` | `gitrepo.Repo.Key` の名前のトークン |
| `credential` | `credential <name> <host>` |
| `provider claude` | `anthropic` ならキーチェーンの `anthropic` と `claude-subscription`（`key` が `keychain` 以外なら、使われないことを言ってから消す。`key` があれば環境変数のことは言わない）、`gateway` なら `claude-gateway <host>` |
| `provider agy` | キーチェーンの `gemini` |
| `tool glab` | キーチェーンの `gitlab`。`tool gcloud` は clam が何も持たないので、そう言って失敗 |

- 何も消さなかったら、そう言って失敗。値が環境変数から来ているなら、その名前を言う。git の helper や apiKeyHelper のものは clam が持っていないので、そう言う。

`clam logout mcp` の OAuth のトークンは、サーバー側でも取り消す。

1. サーバーの認可サーバーのメタデータ（`Login` と同じもの）に `revocation_endpoint` があれば、refresh token を、なければ access token を、RFC 7009 の形で送る。クライアント登録の資格情報を付ける。
2. `revocation_endpoint` がなければ、取り消せないと 1 行言う。
3. 取り消しが失敗しても（届かない、エラーが返る）、手元のトークンとクライアント登録は消し、取り消しが失敗したことを言う。終了コードは成功。
4. 取り消しは手元を消す前にする。トークンがなくなると送るものがない。

固定のトークン、`repo`、`credential`、`provider` は取り消さない。取り消す口がサービスごとに違い、clam は知らない。

## 今のコマンドの扱い

`clam key` と `clam mcp login` はなくす。別名として残さない。

| 今 | これから |
| --- | --- |
| `clam mcp login [-config f] server` | `clam login mcp server [-config f]` |
| `clam key set mcp server`、`clam key set mcp-client server` | `clam login mcp server` |
| `clam key set github owner/name [host]`、`gitlab …` | `clam login repo owner/name` |
| `clam key set anthropic`、`claude-subscription` | `clam login provider claude` |
| `clam key set gemini` | `clam login provider agy` |
| `clam key set gitlab`（`glab` のトークン） | `clam login tool glab` |
| `clam key delete …` | `clam logout …` |

理由:

- 同じことに 2 つの道があると、テストと文書が倍になり、`status` が勧めるコマンドと人が覚えるコマンドが食い違う。
- `clam key set mcp` は名前だけで置くが、これからは URL と結び付けて置く。名前が同じでも意味が違うので、残せば誤解を生む。
- `clam key set github owner/name host` は、clam.json の `repo` と別にホストを指せる。`clam login repo` は clam.json から決めるので、食い違いが起きない。

`clam key` か `clam mcp` を打つと、知らないコマンドとして使い方を出す前に、上の表の新しい形を 1 行出す。

## clam.json の場所

`clam run`、`clam claude`、`clam agy`、`clam login`、`clam logout`、`clam approve` のどれも、同じ順で clam.json を選ぶ。`clam resume` は選ばず、作ったときに記録したパスを読み直す。

1. `-config file` があればそれ。ないと失敗。`-config ''` なら読まない。
2. `-dir folder` があれば `folder/clam.json`。
3. `-repo name` があれば、今いるフォルダの git のチェックアウトの origin（`git remote get-url origin`、git が取ってくる先）が `name` のリポジトリ（clam.json の `repo` のホストと kind で比べる）のときだけ、その一番上の `clam.json`（なければ `./clam.json`）。origin が別のリポジトリを指す、origin がない、チェックアウトの外にいる、のどれかで、読むはずの clam.json があれば、読まずに失敗し、理由と、`-config` で名指すか合うチェックアウトに移るよう言う。読むはずの clam.json がなければ、clam.json なしで動く。リモートから取ることはしない。
4. それ以外は `./clam.json`。
5. 2〜4 のファイルがなければ、clam.json なしで動く。`clam run` は `image` が要るので失敗する（今と同じ）。

`clam claude` と `clam agy` も、`-config` なしでリポジトリの clam.json を読む。チームのメンバーが毎回 `-config` を付けずに済み、付け忘れてチームの rule なしで動くこともない。読んだ clam.json はどれも承認を通るので、リポジトリが持ち込む rule が黙って効くことはない。この既定は、承認と同時か後に入れる。先には入れない。

`-repo` で origin を確かめるのは、別のリポジトリの clam.json で `-repo` のリポジトリを動かさないため。チェックアウトの clam.json が `-ref` のものと違うことはありうるが、読んだ中身は承認を通る。

## 承認

### 何から守るか

- エージェントは同じリポジトリで働き、clam.json を書き換えて push できる。それが merge され、メンバーが pull すると、エージェントが自分の rule を広げたことになる。
- clone したリポジトリは、自分の clam.json を持ち込む。
- 承認は、clam.json が許すことが変わったとき、それを使う人が見てからでないと効かないようにする。

clam の外に置くもの: clam.json の変更をチームで見る仕組み。CODEOWNERS で clam.json の持ち主を決め、ブランチの保護でその人のレビューを必須にする。clam はこれを設定も確認もしない。承認は各自の手元の最後の関門で、チームのレビューの代わりではない。

### 何が変更か

承認の対象は「効く中身」。次をまとめた正規の JSON で、その SHA-256 で比べる。

| 含むもの | 形 |
| --- | --- |
| clam.json | 読んだ値。`$schema` は除く。キーの順や空白は変更にしない |
| preset | 各 preset が展開した rule。`{repo}` は置き換えずに残す。新しい clam で preset の中身が変わればこれが変わる |
| clam.json が指すファイル | 中身そのもの。今はファイルを指すフィールドがなく、`pointedFiles` は空。`claude.managedSettings` が入るときにここに足す |
| 形の版 | 効く中身の形を変えたら上げる。上がれば全員に承認し直しを求める |

含まないもの:

- 資格情報の値（clam.json にないので入らない）。
- ハーネス（`clam claude` など）が足す rule。clam 自身のもので、リポジトリから来ない。
- `-repo`、`-ref`、`-push` などコマンドラインで選ぶこと。打つのはその人自身。

### 置き場所

`os.UserConfigDir()`（`~/Library/Application Support`）の `clam/approved/<clam.json のパスの SHA-256>.json`。フォルダは 0700、ファイルは 0600 で、一時ファイルに書いて rename で置き換える。

```json
{
  "version": 1,
  "path": "/Users/me/src/app/clam.json",
  "approved": "2026-12-21T03:00:00Z",
  "hash": "sha256:…",
  "content": { "…": "承認した効く中身" }
}
```

- パスはシンボリックリンクを解いた絶対パス。
- 記録は書いたバイトのまま読み戻す（`&` や `<` もエスケープしない）。
- 別の版や別のパスの記録は、ないものとして扱う。読めない記録は、そう言ったうえで記録がないものとして聞き、承認すれば置き換える。
- `content` を持つのは、次に変わったとき差分を出すため。値は入っていない。
- エージェント VM からは届かない。ホストのファイルで、VM にマウントしない。

承認済みとみなすのは次のどちらか。

- そのパスの記録の `hash` が、今の効く中身と同じ。
- そのパスの記録はないが、ほかのパスの記録に同じ `hash` がある。同じ中身は同じことしか許さないので、新しい worktree や clone で聞き直さない。このときはそのパスの記録を作り、そう 1 行出す。

### 差分の見せ方

JSON の行の差分ではなく、許すことの足し引きで見せる。前の `content` がなければ、すべてを足したものとして見せる。

- rule は先に合ったものが決めるので、各 rule に順番（`order=N`）を付けて見せる。並べ替えも変更として出る。
- 空白などを含む値は引用符で囲み、別の rule と同じ 1 行に読めないようにする。
- 同じオブジェクトに同じキー（フィールドは大文字小文字だけ違うものも）が 2 つある clam.json は読まない。Go は最後の 1 つだけを読むので、残りが差分に出て何もしないことになる。`env` と `mcpServers`（フィールド名はどの大文字小文字で書いても）の中の名前は書いたとおりに区別する。
- 同じ rule が 2 度あれば、それぞれを別に見せる。`null` と文字列の `"null"`、数のように読める文字列は引用符で区別する。ホストが名前の形でないか、`pathPrefix` が `/` で始まらなければ、`host=` と `pathPrefix=` を分けて見せる。`scheme` は `http` と `https` 以外なら `scheme=` で見せる。

下の例は意味を日本語で書いたもの。`claude.managedSettings` の行は、そのフィールドが入ってからのもの。

```
clam.json: /Users/me/src/app/clam.json が、承認した後に変わった

rule（エージェント）
  + POST https://tracker.example.com/api   資格情報 tracker
  - GET  https://registry.npmjs.org/
preset
  + github-read（資格情報 github-api）
      GET https://api.github.com/repos/{repo}/issues
      …
MCP サーバー
  + docs  https://mcp.docs.example.com/mcp  ツール search_docs
  ~ linear  ツール + create_issue
資格情報
  + tracker  tracker.example.com  bearer  $TRACKER_TOKEN
私的アドレスのホスト
  + git.corp.example
claude.managedSettings（claude-managed-settings.json）
  ~ permissions.allow  + "Bash(npm publish:*)"
image
  ~ alpine:3.22 → alpine:3.23
```

- まとまりは、rule（エージェント、stdio の MCP サーバーごと）、preset（展開した rule も出す）、MCP サーバー（URL、ツール、`oauth`／`token` の別）、資格情報（名前、ホスト、付け方、変数名）、`allow.urls`、`allow.hosts`、私的アドレスのホスト、`repo`、`claude.provider`、managed settings（キーのパスごと）、`image`・`env`・上限。
- 1 つの rule は 1 行: メソッド、scheme とホストとパス、種類（`gitPush` など）、資格情報、`tools`。
- 変わった項目は `~` で、変わったフィールドだけ出す。

### `clam approve`

```
clam approve [-config file | -dir folder | -repo name]
```

1. clam.json を選び、効く中身を作る。読めなければ失敗（承認できるのは、読める clam.json だけ）。
2. 承認済みなら、そう言って終わる。
3. 差分を出し、「承認する？ [y/N]」と聞く。既定は No。
4. y なら記録を書く。

端末がなければ失敗する。承認を飛ばす `-y` は作らない。

### 動かすときの確かめ

`clam run`、`clam claude`、`clam agy`、`clam resume` は、サンドボックスを作る前に、選んだ clam.json が承認済みかを見る。clam.json なしなら見ない。

| 動かし方 | 承認済みでないとき |
| --- | --- |
| 端末で対話（`-p` なし、stdin が端末） | 差分を出して聞く。y なら記録してそのまま始める。N なら何もせず失敗 |
| `-p`、または stdin が端末でない | 聞かずに失敗。`clam approve -config <そのパス>` を出す。選んだファイルそのものを名指すので、どこで打っても同じものを承認する |

`clam resume` は、作ったときに記録した clam.json のパスを読み直すので、同じ確かめをする。止まっているサンドボックスの記録を読むために Apple Container を先に用意し、そのあとで確かめる。

確かめた clam.json は、そのとき読んだバイトのままサンドボックスを作るのに使う。確かめた後にファイルが変わっても、承認していない中身では動かない。

`clam login`、`clam logout`、`clam login status` は承認を求めない。サンドボックスを作らず、エージェントに何も許さないため。代わりに、使う clam.json のパスと、相手の URL やホストを出す。

## 秘密をリポジトリから離す

- clam.json には値の入るフィールドがない。値は `fromEnv` の変数名か、`from` の種類で指すだけ。
- `clam login` が置くのは macOS のキーチェーン（サービス `clam`）だけ。リポジトリにも、clam.json の隣にも、何も書かない。
- 承認の記録は効く中身だけを持ち、値は持たない。置き場所はリポジトリの外。
- `clam login status` と承認の差分は値を出さない。変数名とキーチェーンの名前だけ。
- キーチェーンの名前は、値を送ってよい先（URL、ホスト、リポジトリ）と結び付ける。別のリポジトリの clam.json が同じ名前を書いても、別の先に値は渡らない。
- 値はホストとゲートウェイ VM にだけ渡る（`docs/credential-sources.md`）。

## clam.json の読み方

`clam login`、`clam logout`、`clam login status`、承認は、資格情報の値を解決せずに clam.json を読む。今の `openConfig` は `fromEnv` の変数がないと失敗するので、読むことと値を解決することを分ける。

- 読む: 形の確かめ、preset の展開、指すファイルの読み込みまで。結果は効く中身と、要る資格情報の一覧（種類、名前、出どころ、変数名、キーチェーンの名前、送る先）。
- 解決する: 一覧の各出どころから値を得る。サンドボックスを始めるときだけ。

効く中身と資格情報の一覧は、同じ読み込みの結果から作る。`status` と承認と実際に動かすときで、clam.json の読み方が食い違わない。

## 部品と置き場所

| 置き場所 | 1 つの仕事 |
| --- | --- |
| `cmd/clam/login.go` | `clam login`、`clam login status`、`clam logout` の引数と、種類ごとの手順。値を探さずに clam.json を読む `parseConfig` |
| `cmd/clam/approve.go` | 効く中身を作ること、`clam approve`、動かすときの確かめ、端末で聞くこと |
| `cmd/clam/sections.go` | 効く中身を、人が読むまとまりと項目に直すこと |
| `cmd/clam/locate.go` | clam.json の場所を選ぶこと。`-repo` で origin を確かめること |
| `cmd/clam/config.go` | `credentials` の `fromEnv` を省けるようにし、省けばキーチェーンから読む |
| `host/approval` | 正規の JSON と hash、記録の読み書き、2 つのまとまりの差分 |
| `host/mcp` | キーチェーンの名前に URL のホストを入れる |
| `host/mcp/oauth` | `Keeper.Kept`（サーバーに聞かずに今のトークン）、`Keeper.Forget`（`revocation_endpoint` に送ってから消す） |
| `cmd/clam/keys.go` | 聞いて置く `keyPrompt` だけを残す。`clam key` と `clam mcp login`（`mcplogin.go`）はなくす |

`host/approval` は clam.json の型を知らない。差分は、`cmd/clam` が効く中身を「まとまり → 項目の名前 → 1 行の表し方」に直したものを比べる。

## テスト

| 部品 | テスト |
| --- | --- |
| `host/approval` | 正規化: キーの順と空白で hash が変わらない。`$schema` で変わらない。どのフィールドを変えても変わる。指すファイルの中身で変わる。preset の展開で変わる。版で変わる |
| | 記録: パスごとに書き、読み戻せる。パーミッション 0700／0600。途中で落ちても前の記録が残る（rename）。シンボリックリンクを解いたパスで引く。同じ hash がほかのパスにあれば承認済み |
| | 差分: rule・preset・MCP サーバー・資格情報・私的アドレス・managed settings・`image` の足し引きと変化を、固定した出力（golden）で比べる。前の記録がないときはすべて足したもの。値が出ないこと（変数名に値を入れた偽の環境で、出力に値がない） |
| `cmd/clam`（承認） | 承認済みなら聞かずに始める。変わっていれば、端末ありで y は始めて記録し、N は始めない。`-p` と端末なしは失敗し、`clam approve -config <パス>` を出す。`clam resume` も確かめる。clam.json なしなら確かめない |
| `cmd/clam`（場所） | `-config`、`-config ''`、`-dir`、`./clam.json`、ファイルがないときの表。`-repo`: origin が合えばチェックアウトの一番上の clam.json（なければ `./clam.json`）、別のリポジトリ、origin なし、チェックアウトの外で読むはずの clam.json があれば理由を言って失敗し、なければ clam.json なしで動く。URL の形の違い（https と ssh、`.git` の有無）を同じリポジトリと読む。origin は git が取ってくる先（2 つ目の URL ではない）。`clam run` は clam.json なしで失敗。`clam claude` は読む |
| `cmd/clam`（読み方） | `fromEnv` の変数がなくても読めて、一覧に変数名が入る。解決は今と同じく失敗する |
| `cmd/clam`（login） | 種類ごと、出どころごとの表のテスト。偽のキーチェーンと偽の環境で: 環境変数があれば何も置かない、なければ聞いて置く、`fromEnv` だけのものは置かずに失敗。`credential`: `fromEnv` なしは聞いて `credential <name> <host>` に置く、`fromEnv` ありは置かずに変数を言う。偽の `git`、apiKeyHelper、gateway の `command` を `PATH` に置き、1 度だけ動くこと、値を置かないこと。OAuth は偽のサーバーで `Login` が呼ばれ、URL とクライアントで決まる名前に置くこと |
| `cmd/clam`（status） | 状態の表（`ready`、`missing`、`not checked`）と終了コード。コマンドを動かさない、ブラウザを開かない、キーチェーンに書かない（偽のキーチェーンで書き込みがないこと）。値を出さない。勧めるコマンドを打つとその行が `ready` になること |
| `cmd/clam`（logout） | 種類ごとに消す名前。何もなければ失敗。環境変数から来るものは名前を言う。OAuth: 偽の認可サーバーが取り消しを受けること、`revocation_endpoint` がなければ言うこと、取り消しが失敗しても手元が消え、失敗を言って成功で終わること |
| `cmd/clam`（引数） | 素の `clam login` は使い方を出して失敗し、何も読まない。`status` が種類として読まれない。`clam key`、`clam mcp` は新しい形を出す |
| `cmd/clam`（credential の読み方） | `fromEnv` なしならキーチェーン、ありなら変数。キーチェーンの名前がホストで変わる |
| `host/mcp` | キーチェーンの名前が URL のホストで変わる。同じ名前で別の URL の clam.json に、置いたトークンが渡らない |

手で確かめること: 新しいメンバーとして、`clam login status` が勧めるコマンドを上から打っていき、`clam claude -repo …` が動くこと。エージェントに clam.json の rule を足させて push させ、pull した後の `clam claude` が差分を出して止まること。

## 作る順番と待つもの

| 順 | 何を | 待つもの |
| --- | --- | --- |
| 1 | 読むことと解決することを分け、要る資格情報の一覧を作る | `claude/rule-presets-6f9155`（`config.go`、preset）と `claude/token-sources-bd6ec9`（`repo` の出どころ、私的アドレスのホスト）が main に入ること |
| 2 | `host/approval`、`clam approve`、動かすときの確かめ（`-config` を付けたときと `clam run` の `./clam.json`） | 1 |
| 3 | `clam login mcp`、`clam login repo`、`clam login credential`、`clam logout` の同じ種類（OAuth の取り消しを含む）、MCP のキーチェーンの名前、`credentials` のキーチェーン | 1 |
| 4 | `clam login provider`（`anthropic` と `agy`） | 1 |
| 5 | `clam login status` | 3、4 |
| 6 | `clam key`、`clam mcp login` をなくし、README と `docs/config.md` を直す | 3、4 |
| 7 | clam.json の場所（`-dir` と、`clam claude`／`clam agy` の既定） | 2 |
| 8 | `provider` の `gateway`。managed settings のファイルを効く中身に入れる（`pointedFiles` に足す） | `docs/claude-harness.md` の clam.json の `claude` と `gateway` |

2 と 3 と 4 は互いに関わらない。7 は 2 より先に入れない。

## 後に回すもの

- 端末なしで承認する手段（スクリプトや CI のための `clam approve -y` など）。今は端末で承認する。
- `clam login status` で、コマンドで得る出どころも動かして確かめる選び方（`-check` など）。今は `PATH` にあるかだけを見る。
- `clam login provider claude` の `vertex`。`docs/claude-harness.md` で後に回したのに合わせる。
