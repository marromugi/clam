# `clam claude` が Claude Code に渡すもの

`clam claude` がエージェント VM の Claude Code に何を渡すかの設計。次の 3 つを決める。

- どのモデルの提供元に届くか（`claude.provider`）
- 読み取り専用で渡す managed settings
- ホストの `~/.claude` のうち、何を写すか

資格情報の出どころと更新は `docs/credential-sources.md`、clam.json の各フィールドは `docs/config.md`、clam.json の場所と承認は `docs/team-config.md`、監査の記録は `docs/audit-log.md` に従う。

## clam.json の `claude`

| フィールド | 型 | 既定 | 中身 |
| --- | --- | --- | --- |
| `claude.provider` | `type` で種類が決まるオブジェクト | `{"type": "anthropic"}` | モデルの提供元。`anthropic` か `gateway` |
| `claude.managedSettings` | 文字列 | なし | チームの managed settings のファイル。clam.json からの相対パス |
| `claude.managedClaudeMd` | 文字列 | なし | チームの `CLAUDE.md`。clam.json からの相対パス |
| `claude.copyUserConfig` | 真偽 | `true` | ホストの `~/.claude` の一部を写すか（「`~/.claude` の写し」） |

`claude.provider` は `cmd/clam/config.go` の `union` と `readKind` で読む。種類のフィールドしか書けず、スキーマ（`cmd/clam/schema/clam.schema.json`）にも `type` ごとに出る。

`clam claude` は `-config` で名指した clam.json だけを読む。`-config` なしで見つけることと承認は、`claude/login-design-7d27d3` の `docs/team-config.md` と一緒に入る。

### `"type": "anthropic"`

Claude API（`api.anthropic.com`）に、API キー、apiKeyHelper の鍵、またはプランのトークンで届く。鍵を選ぶ順は [agents.md](agents.md#claude-code) のとおり（`-key-helper`、`ANTHROPIC_API_KEY`、managed settings と `~/.claude/settings.json` の apiKeyHelper、`CLAUDE_CODE_OAUTH_TOKEN`、キーチェーン）。`key` を書くと、その出どころだけを見る（`apiKeyHelper`、`command`、`keychain`、`env`。形は `docs/config.md`）。

```json
{"claude": {"provider": {"type": "anthropic"}}}
```

### `"type": "gateway"`

会社の API ゲートウェイ。Anthropic の Messages API の形で話すもの。

| フィールド | 必須 | 中身 |
| --- | --- | --- |
| `baseUrl` | はい | `https://` で始まる URL。パスを含んでよい（`https://llm.corp.example/anthropic`）。ポート・ユーザー・クエリ・フラグメント・エスケープは書けず、ホストは小文字 |
| `token` | はい | トークンの出どころ。下の表 |
| `header` | いいえ | トークンを入れるヘッダ。既定は `Authorization`（`Bearer` を付ける）。`x-api-key` などほかの名前なら、その値そのまま |

`token`:

| `token` | 出どころ | 更新 |
| --- | --- | --- |
| `{"fromEnv": "VAR"}` | clam の環境変数 `VAR` | しない |
| `{"from": "keychain"}` | キーチェーンの `claude-gateway <host>`。なければ聞く | しない |
| `{"from": "command", "command": "…"}` | ホストで動かすコマンドの出力 | 決まった時間ごと（`ttlMs`、既定 5 分） |
| `{"from": "command"}` | `command` を省くと、managed settings と `~/.claude/settings.json` の apiKeyHelper | 同上 |

```json
{
  "privateHosts": ["llm.corp.example"],
  "claude": {
    "provider": {
      "type": "gateway",
      "baseUrl": "https://llm.corp.example/anthropic",
      "token": {"from": "command", "command": "corp-llm-token"},
      "header": "x-api-key"
    },
    "managedSettings": "claude/managed-settings.json",
    "managedClaudeMd": "claude/CLAUDE.md"
  }
}
```

ゲートウェイのホストが私的アドレスにあるなら、clam.json の `privateHosts` に入れる。`gateway` は何も足さない。

`baseUrl` が `api.anthropic.com` なら読み込みで拒む。ほかのモデル API のホスト（`guest/gateway/acting.go` の `modelAPIHosts`）は、読み込みでは拒まず、ゲートウェイがリクエストのたびに拒む。

`gateway` では `-key-helper` は使えない（Claude API の鍵のためのもの）。キーチェーンには `clam login provider claude` で置く（clam.json の `claude.provider` が gateway のとき、Claude API の鍵の代わりにこのトークンを扱う）。

## モデルへの経路

どの種類でも、エージェント VM に本物の資格情報は入らない。VM の Claude Code は代わりの値（`in-the-gateway`）を送り、ゲートウェイ VM がそれを本物に置き換える。

### エージェント VM に入るもの

| | anthropic | gateway |
| --- | --- | --- |
| 代わりの値 | `ANTHROPIC_API_KEY`、プランなら `CLAUDE_CODE_OAUTH_TOKEN` | `header` が `x-api-key` なら `ANTHROPIC_API_KEY`、それ以外は `ANTHROPIC_AUTH_TOKEN` |
| 経路の環境変数 | なし | `ANTHROPIC_BASE_URL` |
| 空にする経路の環境変数 | `ANTHROPIC_BASE_URL`、`CLAUDE_CODE_USE_VERTEX`、`CLAUDE_CODE_USE_BEDROCK`、`CLAUDE_CODE_USE_FOUNDRY`、`ANTHROPIC_VERTEX_BASE_URL` | anthropic の列から `ANTHROPIC_BASE_URL` を除いたもの |
| ゲートウェイが足すもの | x-api-key、Bearer、または両方 | `header` に本物の値 |
| rule | Messages API、`/api/claude_code/settings` と `policy_limits` の GET | 下の「gateway の rule」 |

どの種類でも次も入れる。

- `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`
- `DISABLE_UPDATES=1`
- `USE_BUILTIN_RIPGREP=0`

経路の環境変数と上の 3 つ（あわせて「clam の環境変数」と呼ぶ）は、VM のプロセスの環境と、managed settings の `env` の両方に入れる。Claude Code は settings の `env` をプロセスの環境より優先し、managed settings はどの settings よりも優先する。だから、プロジェクトの `.claude/settings.json` やユーザーの settings が経路を変えることはない。空にするものは `""` を入れる（Claude Code の文書が、シェルの値を消す方法として示している）。

`ANTHROPIC_API_KEY` を使うときは、今と同じく `~/.claude.json` の `customApiKeyResponses` で代わりの値を承認済みにしておく。`ANTHROPIC_AUTH_TOKEN` には承認の確認がない。

`--disallowedTools WebSearch,WebFetch` は両方の種類に付ける。

### gateway の rule

`baseUrl` のホストを `host`、パスを `base`（末尾の `/` は除く）とする。

| メソッド | パス | 種類 |
| --- | --- | --- |
| POST | `base + "/v1/messages"` | `messagesApi: true`。前方一致なので `/v1/messages/count_tokens` も入る |
| HEAD | `base + "/api/hello"` | 普通の rule。Claude Code の接続確認 |

どちらにも資格情報 `clam-claude-gateway` を付ける。付け方は `header` が空か `Authorization` なら `policy.Bearer`、それ以外は `policy.Header`。

`header` が `Authorization` でないとき、Claude Code は `Authorization: Bearer in-the-gateway` も送る。ゲートウェイは送り主のヘッダを `guest/gateway/request.go` の `sentHeaders` にあるものしか送らず、`Authorization` はそこにないので、何も足さなくても上流には届かない。`guest/gateway` の `TestMessagesAPIGateway` がこれを確かめる。

`ANTHROPIC_CUSTOM_HEADERS` は使わない。

### モデル API のホストの漏れ

`modelAPIHosts` は Vertex のマルチリージョンのホスト（`aiplatform.us.rep.googleapis.com` など、`aiplatform\.[a-z0-9-]+\.rep\.googleapis\.com`）も含み、ほかの Vertex のホストと同じく拒む。

## managed settings

チームに MDM も claude.ai の Team や Enterprise もないので、server-managed settings は使えない。clam が managed settings を作って渡す。

### 作り方

`host/harness/claude` がサンドボックスを始めるたびに、1 つの `managed-settings.json` を作る。

1. `claude.managedSettings` のファイルを JSON のオブジェクトとして読む。なければ `{}`。
2. 次のキーがあれば、読み込みで拒む。
   - `apiKeyHelper`、`awsAuthRefresh`、`awsCredentialExport`、`gcpAuthRefresh`、`customHeadersHelper`、`otelHeadersHelper`。ホストで動くはずのコマンドや、別の経路の資格情報を VM で動かすことになるため。
   - `permissions.disableBypassPermissionsMode`。clam は `--dangerously-skip-permissions` で動かす（VM が境界）。これがあると Claude Code はそのフラグを無視し、`-p` では止まる。許可を聞く動きは作らない。
3. `env` に clam の環境変数を入れる。同じキーがファイルにあれば clam の値で上書きし、上書きしたキーを標準エラーに出す。

これで、managed settings とゲートウェイの rule が別の場所を指すことはない。

clam.json の `env`（エージェントのプロセスの環境）に clam の環境変数か代わりの値の変数と同じキーがあれば、読み込みで拒む。

### 置き場所

エージェントの root の `/etc/claude-code/` に、読み取り専用で置く。

| ファイル | 中身 |
| --- | --- |
| `managed-settings.json` | 上で作ったもの。いつも置く |
| `CLAUDE.md` | `claude.managedClaudeMd` のファイルそのまま。なければ置かない |

ファイルごとではなくフォルダごと読み取り専用にする。Claude Code は同じフォルダの `managed-settings.d/*.json` と `managed-mcp.json` も managed として読むので、エージェントがそこに書けてはいけない。

### 読み取り専用の入れ子のマウント

`confine.Root.ReadOnly` は最上位のフォルダしか取らない。`/etc` は overlay で、upper の中のフォルダの写しはすべてエージェントの uid が持つ（`prepareLayer`）。だから `/etc/claude-code` をただ置いただけでは、エージェントが名前を変えたり消したりして、自分の `managed-settings.json` を置ける。

`confine.Root.Binds` で、入れ子のフォルダを読み取り専用で見せる。

```go
// Bind は VM の From を、root の中の To に読み取り専用で見せる。
type Bind struct{ From, To string }
```

決まり:

- `To` は最上位のフォルダのすぐ下（`/etc/claude-code` のように `/<top>/<name>`）。`<top>` は overlay のフォルダで、`notOverlaid`（`/dev`、`/proc`、`/run`、`/sys`、`LayerRoot`）、`ReadOnly`、`Shared`、`Hidden` ではないこと。だから `To` の親は overlay のマウントポイントそのもので、エージェントが名前を変えたりシンボリックリンクに替えたりできない。
- `From` は VM の中のフォルダ。
- `enterRoot` で、overlay と `Shared` をマウントした後、pivot_root の前にバインドする。`To` がなければ init（root）が作り、フォルダでないものがあれば始めない。`MS_BIND` の後、`MS_REMOUNT|MS_BIND|MS_RDONLY|MS_NOSUID|MS_NODEV|MS_NOEXEC` で読み取り専用にする。
- マウントポイントは、同じマウント名前空間の中では rename も rmdir もできない（`EBUSY`）。空でないので、別のフォルダを rename で重ねることもできない（`EEXIST`）。エージェントには `CAP_SYS_ADMIN` がなく、ユーザー名前空間も作れないので（`DenyUserNamespaces`、seccomp）、umount もマウントし直しもできない。中のファイルは読み取り専用のマウントなので書けない（`EROFS`）。

ホストからの渡し方は、`sandbox.Spec.ReadOnly` で一般にする。

```go
// ReadOnlyDir はエージェントの root の Path に、読み取り専用で見せるファイル。
type ReadOnlyDir struct {
	Path  string
	Files map[string]File // Path からの相対の名前
}
```

ホストは各フォルダのファイルを VM の `/clam/ro-<番号>/` に書き（`/clam` はすでにエージェントに読み取り専用）、`policy.Agent` の `Process.Binds` に `{From: "/clam/ro-<番号>", To: Path}` を入れる。`policy` は、`From` が `/clam` のすぐ下で、`To` が clam の使う最上位のフォルダ（`/clam`、`/dev` など）と `Shared` の下にないことを確かめ、同じ `To` の 2 回目を拒む。agent-init はそれを `confine.Root.Binds` に渡す。MCP サーバーの root には渡さない。ファイルの中身は、資格情報の値が入っていないかを `Spec` のほかの部分と同じく確かめる。

### これが守るもの、守らないもの

守るもの:

- エージェントと、プロンプトインジェクションを受けた Claude Code が、managed settings や managed の `CLAUDE.md` を書き換えたり、別の managed settings を足したりすること。
- プロジェクトやユーザーの settings で、managed の設定（経路の環境変数を含む）を上書きすること。

守らないもの:

- ホストのユーザー。チームのファイルを書き換えられるし、clam を作り直せる。チームの決まりを強制する仕組みではなく、配る仕組み。
- エージェントが自分の overlay の中で Claude Code 自身のファイルを書き換えること。`/usr` などはエージェントが書ける overlay なので、managed settings を読まない Claude Code に作り替えられる。

本当の境界は今と同じくゲートウェイの rule。managed settings が破られても、届く先と付く資格情報は変わらない。

## `~/.claude` の写し

サンドボックスを始めるたびに、ホストの `~/.claude`（`CLAUDE_CONFIG_DIR` があればそこ）から次を写し、エージェントの `~/.claude` の前の写しを置き換える。`claude.copyUserConfig` が `false` なら写さない。

| 写すもの | 扱い |
| --- | --- |
| `settings.json` | 下の「settings.json から除くキー」を除いて写す |
| `CLAUDE.md` | そのまま |
| `rules/` | そのまま |
| `commands/` | そのまま |
| `agents/` | そのまま |
| `skills/` | そのまま |
| `output-styles/` | そのまま |
| `keybindings.json` | そのまま |

写さないもの:

| もの | 理由 |
| --- | --- |
| `projects/` | 他のプロジェクトの会話の記録と自動メモリ。VM に入れば、許された経路のどれかで外に出うる |
| `history.jsonl` | 他のプロジェクトで打ったプロンプト。同上 |
| `todos/` | 他の会話の作業。同上 |
| `.credentials.json` | ログインの資格情報。VM には本物の資格情報を入れない |
| `~/.claude.json` | アカウントの情報とプロジェクトごとの状態。ユーザースコープの MCP サーバー（stdio）は、VM で動けばエージェントの uid で動き、送り主として分かれない。VM の `~/.claude.json` は今と同じく `startScript` が作る |
| `plugins/` | 入れたプラグインは marketplace から取り直すもので、ネットワークが要る |
| 上の表にないもの | 写すものは名前で選ぶ。Claude Code に増えたものは、ここに足すまで写さない |

### 写し方

- ホストの `host/harness/claude` が写すものを集め、`ReadOnlyDir` として `/etc/clam-claude-config` に置く。
- エージェントの `startScript` が、Claude Code を始める前に、写すものの名前ごとに `$HOME/.claude/<名前>` を消してから `/etc/clam-claude-config/<名前>` を写す。ホストにないものは VM からも消える。エージェントの uid で写すので、持ち主はエージェント。
- エージェントが写しを変えてもよい。次に始めるときに上書きされる。`commands/` などにエージェントが足したものも消える。
- `$HOME/.claude/projects/` は消さない。`-continue` がサンドボックスの中の会話を使う。
- ホストの側では、シンボリックリンクはたどる（dotfiles のリポジトリからリンクすることが多いため）。普通のファイルとフォルダのほかは飛ばす。合わせて 64 MiB、1 万ファイルを超えたら、どの項目かを言ってサンドボックスを始めない。

### settings.json から除くキー

ホストでしか意味がないキーを除き、残りはそのまま写す。Claude Code に settings のキーが増えても、そのまま渡る。

| キー | 理由 |
| --- | --- |
| `apiKeyHelper` | ホストの clam がすでに動かしている（`host/harness/claude/helper.go`）。VM には本物の鍵の出どころがない |
| `awsAuthRefresh`、`awsCredentialExport`、`gcpAuthRefresh`、`customHeadersHelper`、`otelHeadersHelper` | ホストの資格情報を得るコマンド |
| `hooks` | 下の「hooks」 |
| `statusLine`、`fileSuggestion` | ホストのスクリプトを指すコマンド。写さないファイルを指していることが多い |
| `enabledPlugins`、`extraKnownMarketplaces` | `plugins/` を写さない。marketplace を取りに行けば、ゲートウェイに拒まれるだけ |
| `forceLoginMethod`、`forceLoginOrgUUID` | VM ではログインしない |
| `env` の clam の環境変数と `VERTEX_REGION_CLAUDE_*` | 経路は clam が決める。managed settings が上書きするので効かないが、紛らわしいので除く |
| `env` の資格情報（`ANTHROPIC_API_KEY`、`ANTHROPIC_AUTH_TOKEN`、`CLAUDE_CODE_OAUTH_TOKEN`、`ANTHROPIC_CUSTOM_HEADERS`、Bedrock・Foundry・AWS・Google のもの。`host/harness/claude` の `hostOnlyEnv`） | 資格情報。VM には本物の資格情報を入れない。managed settings の `env` にあれば拒む |
| `permissions.disableBypassPermissionsMode` | managed settings と同じ理由。あれば Claude Code が VM の中で止まる |

`env` のほかのキー、`permissions`、`model` などは写す。

### hooks

ユーザーの settings.json の `hooks` は写さない。

- ホストのために書かれたもの（macOS の通知、ホストのパス、ホストにしかないコマンド）が多い。VM で失敗すると、終了コード 2 のものはツールを止める。
- 安全のために除くのではない。VM の hooks はエージェントの uid で動き、エージェントにできること以上はできない。

サンドボックスの中で動かしたい hooks は、チームの managed settings に書く。VM のために書かれたものだけが動く。

## 部品と置き場所

| 置き場所 | 1 つの仕事 |
| --- | --- |
| `host/provider/anthropic` | Claude API と、Messages API の形で話す会社のゲートウェイへの rule と資格情報。`Key` と `Gateway` |
| `host/harness/claude` | Claude Code を動かすこと。provider から VM の環境変数と代わりの値を決める、managed settings を作る、`~/.claude` の写しを作る、コマンドを組む |
| `cmd/clam` | clam.json の `claude` を読み、`union` で provider を選び、スキーマに出す |
| `host/sandbox` | `Spec.ReadOnly` を VM に渡す |
| `policy` | `Agent` の `Binds` |
| `guest/gateway` | `modelAPIHosts` のマルチリージョンのホスト |
| `guest/confine` | `Root.Binds` で、入れ子のフォルダを読み取り専用で見せる |
| `guest/agent/init` | `policy.Agent` の `Binds` を `confine.Root` に渡す |

`host/harness/claude` は provider を次の形でだけ知る。

```go
// Provider は Claude Code がモデルに届く経路。
type Provider interface {
	// Apply は spec に rule と資格情報、更新する出どころを足す。
	Apply(spec *sandbox.Spec) error
	// Env はエージェント VM と managed settings の env に入れる経路の環境変数と、
	// 代わりの値を入れる変数の名前。
	Env() (route map[string]string, standIn string)
}
```

`anthropic.Key` と `anthropic.Gateway` がこれを満たす。どの provider を作るかは `cmd/clam` が clam.json から決める。

## テストと確認

| 部品 | テスト |
| --- | --- |
| `guest/gateway` | `aiplatform.us.rep.googleapis.com` などが、rule や grant があっても拒まれること。gateway の rule で、上流に届くのが本物のトークンだけで `Authorization: Bearer in-the-gateway` が届かないこと、`count_tokens` と `HEAD /api/hello` が通り、`base` の外とサーバー側のツールが拒まれること（`TestMessagesAPIGateway`） |
| `guest/confine`、`policy` | `Bind` の決まりの単体テスト |
| `guest/agent/vmtest` | VM テスト: エージェントとして `/etc/claude-code` の中身がホストの書いたものと同じこと。中のファイルの書き込み・削除・新しいファイルが `EROFS`、rename と rmdir が `EBUSY`、`/etc/claude-code.new` を rename で重ねると失敗し中身が変わらないこと、umount が `EPERM`。`without` の `root` ではこれらが失敗すること |
| `host/provider/anthropic` | `Gateway` の rule、ヘッダの種類と付け方、`baseUrl` の拒否 |
| `host/harness/claude` | managed settings: clam の環境変数が勝つこと、拒むキー、`CLAUDE.md` の有無。settings.json から除くキー。写すものと写さないもの、シンボリックリンク、上限、`startScript` の写し方。provider ごとの VM の環境変数と代わりの値 |
| `host/sandbox` | `ReadOnly` の `Binds` とファイルの書き方、資格情報の値の検査 |
| `cmd/clam` | 2 種類の読み込みと拒否、トークンの出どころ、チームのファイルの読み方、`TestSchemaPinned`、`TestSchemaExamples` |
| `host/sandbox/vmtest` | VM テスト（`TestClaudeGateway`）: 本物の `claude -p` を、example.com をゲートウェイとして動かす。ゲートウェイを通って example.com の答え（405）が Claude Code に届くこと、managed settings の `model` とユーザーのコマンドが効くこと、`/etc/claude-code` に書けないこと、トークンがエージェントに見えないこと |

手で確かめること（CI ではしない）: 会社のゲートウェイで `clam claude` を動かし、会話ができること。`clam log` で、拒否が fast mode の確認（`api.anthropic.com`）など予想したものだけであること。

clam.json を `-config` なしで読むことは `docs/team-config.md`（`claude/login-design-7d27d3`）の承認と一緒に入る。それまでは `-config` で読む。

## 後で作るもの: Vertex AI

最初は作らない。作るときのために、分かっていることを残す。

### 形

clam.json の `claude.provider` に `{"type": "vertex", "project": "…", "region": "…"}` を足す。エージェント VM には `CLAUDE_CODE_USE_VERTEX=1`、`CLAUDE_CODE_SKIP_VERTEX_AUTH=1`、`ANTHROPIC_VERTEX_PROJECT_ID`、`CLOUD_ML_REGION` を入れ、ゲートウェイが `Authorization: Bearer` を足す。リージョンは 1 つで、`VERTEX_REGION_CLAUDE_*` は空にする。

ホストはリージョンで決まる。

| `region` | ホスト |
| --- | --- |
| `global` | `aiplatform.googleapis.com` |
| `us`、`eu` | `aiplatform.us.rep.googleapis.com`、`aiplatform.eu.rep.googleapis.com` |
| それ以外 | `<region>-aiplatform.googleapis.com` |

rule は、そのホストへの POST で、パスの前方一致が `/v1/projects/<project>/locations/<region>/publishers/anthropic/models`。資格情報は bearer。

### ゲートウェイの検査

Vertex のホストを `modelAPIHosts` から外し、どの rule や grant で通っても `checkVertexEndpoint` をかける（`api.anthropic.com` と同じ扱い）。

- メソッドは POST、クエリはなし。
- パスは `/v1/projects/<p>/locations/<l>/publishers/anthropic/models/<m>:rawPredict` か `:streamRawPredict`。`<m>` が `count-tokens` なら `rawPredict` だけ。
- `<l>` がホストと合う。
- 本文は `checkMessages` と同じ読み方で読む。許すフィールドから `model` を除き、`anthropic_version` を足す。`checkMessages` は許すフィールドの一覧を引数に取る形に分ける。
- ほかのパス（ほかの publisher、エンドポイントなど）は拒む。

### トークン

ホストで `gcloud config config-helper --format=json` を動かし、`credential.access_token` を値、`credential.token_expiry` を期限とする。`credential-sources.md` の「ホストのコマンド」の出どころで、期限が分かるので、期限の前に取り直す。gcloud はその時のアカウントを使う。

### 最初に確かめること

最初の VM テストで、`CLAUDE_CODE_SKIP_VERTEX_AUTH=1` だけで Claude Code が Vertex に送るかを確かめる。送るなら、上の形で足りる。

送らない（「ログインしていない」で止まる）なら、別の調べもの（`throwaway` の `internal/google`）がしたように、サンドボックスに代わりのアカウントを見せる。そこでは、gcloud と Google のライブラリは、資格情報をゲートウェイが足すだけではログインしていないとして止まった。

- **代わりの鍵:** その場で作ったサービスアカウントの鍵ファイル。RSA の鍵は本物だが、どのアカウントのものでもない。`token_uri` は `https://oauth2.googleapis.com/token`。
- **代わりのメタデータサーバー:** サンドボックスの中の `127.0.0.1:8174`。`GCE_METADATA_HOST`、`GCE_METADATA_IP`、`GCE_METADATA_ROOT` でそこを指す。プロジェクト、アカウントのメール、スコープ、トークン（代わりの値）、署名のない ID トークンを返す。`Metadata-Flavor: Google` のないリクエストと `X-Forwarded-For` のあるリクエストは拒む。
- **トークンの交換:** `oauth2.googleapis.com/token` にはゲートウェイ自身が答え、代わりの値を返す。Google には何も聞かない。
- **置き換え:** ツールはその代わりの値を `Authorization: Bearer` で送り、ゲートウェイが本物のトークンに置き換える。
- **送らない先:** 答えが資格情報や秘密になるサービス（`iam`、`iamcredentials`、`oauth2`、`secretmanager`、`sts` の `*.googleapis.com`）には、本物の資格情報を付けない。
- gcloud には `CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE` でゲートウェイの証明書を信じさせる。

### サンドボックスの中の gcloud と Google の SDK

サンドボックスの中で gcloud や Google の SDK を動かすには、Claude Code がどうであれ、上の代わりのアカウントが要る。これは Vertex とは別の、後の仕事。

### 合わせて直すもの

`docs/team-config.md` の `clam login provider claude` の `vertex` は `gcloud auth print-access-token` を動かすと書いている。Vertex を作るときに `config-helper` に揃える。

## Claude Code の文書で確かめられなかったこと

code.claude.com で確かめた。次は文書から確かめられなかったので、VM テストと手での確認で見る。

- apiKeyHelper の出力が `/v1/messages` でどのヘッダに入るか（clam は両方に付ける）。
- gateway の種類で、`/api/claude_code/settings` のようなパスを `ANTHROPIC_BASE_URL` の下に取りに行くか。行けば rule がないので拒まれ、監査の記録に残る。
- settings の `env` に `""` を入れたとき、Claude Code がそれを「ない」と同じに扱うか。文書は、シェルの `CLAUDE_CODE_USE_VERTEX` を消す方法としてだけ書いている。
- fast mode の確認は、ゲートウェイの種類でも `api.anthropic.com` に行くと文書にある。gateway の種類では rule がないので拒まれる。それで Claude Code が困らないか。
- Vertex について: `CLAUDE_CODE_SKIP_VERTEX_AUTH=1` のときの `Authorization`、本文に `model` を入れないこと、`count-tokens:rawPredict` と起動時のモデルの確認が呼ぶパス。

## 未決

1. clam.json が名指す `claude.managedSettings` と `claude.managedClaudeMd` のファイルの中身も、`clam approve` の承認に含めるか。`docs/team-config.md` の承認は clam.json の変更を見る。ファイルが変わっても clam.json は変わらない。
