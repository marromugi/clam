# `clam claude` が Claude Code に渡すもの

`clam claude` がエージェント VM の Claude Code に何を渡すかの設計。次の 3 つを決める。

- どのモデルの提供元に届くか（`claude.provider`）
- 読み取り専用で渡す managed settings
- ホストの `~/.claude` のうち、何を写すか

資格情報の出どころと更新は `docs/credential-sources.md`、clam.json の各フィールドは `docs/config.md`、監査の記録は `docs/audit-log.md` に従う。

## clam.json の `claude`

| フィールド | 型 | 既定 | 中身 |
| --- | --- | --- | --- |
| `claude.provider` | `type` で種類が決まるオブジェクト | `{"type": "anthropic"}` | モデルの提供元。下の 3 種類 |
| `claude.managedSettings` | 文字列 | なし | チームの managed settings のファイル。clam.json からの相対パス |
| `claude.copyUserConfig` | 真偽 | `true` | ホストの `~/.claude` の一部を写すか（「`~/.claude` の写し」） |

`claude.provider` は `cmd/clam/config.go` の `union` と `readKind` で読む。種類のフィールドしか書けず、スキーマ（`cmd/clam/schema/clam.schema.json`）にも `type` ごとに出る。

`clam claude` が clam.json を読むのは、今と同じく `-config` を付けた時だけ。

### `"type": "anthropic"`

今の動きそのもの。Claude API（`api.anthropic.com`）に、API キー、プランのトークン、または apiKeyHelper の鍵で届く。鍵を選ぶ順（`-key-helper`、`ANTHROPIC_API_KEY`、`CLAUDE_CODE_OAUTH_TOKEN`、キーチェーン、managed settings と `~/.claude/settings.json` の apiKeyHelper）は変えない。フィールドはない。

```json
{"claude": {"provider": {"type": "anthropic"}}}
```

### `"type": "vertex"`

Vertex AI の Claude に届く。

| フィールド | 必須 | 中身 |
| --- | --- | --- |
| `project` | はい | Google Cloud のプロジェクト ID |
| `region` | はい | `global`、`us`、`eu`、または `us-east5` のようなリージョン |

```json
{
  "claude": {
    "provider": {"type": "vertex", "project": "acme-ai", "region": "global"},
    "managedSettings": "claude-managed-settings.json"
  }
}
```

トークンは、ホストで動かす `gcloud auth print-access-token` の出力。ユーザーが gcloud にログインしていることが前提。

### `"type": "gateway"`

会社の API ゲートウェイ。Anthropic の Messages API の形で話すもの。

| フィールド | 必須 | 中身 |
| --- | --- | --- |
| `baseUrl` | はい | `https://` で始まる URL。パスを含んでよい（`https://llm.corp.example/anthropic`） |
| `token` | はい | トークンの出どころ。下の表 |
| `header` | いいえ | トークンを入れるヘッダ。既定は `Authorization`（`Bearer` を付ける）。`x-api-key` などほかの名前なら、その値そのまま |

`token`:

| `token` | 出どころ | 更新 |
| --- | --- | --- |
| `{"fromEnv": "VAR"}` | clam の環境変数 `VAR` | しない |
| `{"from": "keychain"}` | キーチェーンの `claude-gateway <host>`。なければ聞く | しない |
| `{"from": "command", "command": "…"}` | ホストで動かすコマンドの出力 | 決まった時間ごと（`ttlMs`、既定 5 分） |
| `{"from": "command"}` | `command` を省くと、今の apiKeyHelper を選ぶ順で見つけたコマンド | 同上 |

```json
{
  "privateHosts": ["llm.corp.example"],
  "claude": {
    "provider": {
      "type": "gateway",
      "baseUrl": "https://llm.corp.example/anthropic",
      "token": {"from": "command", "command": "corp-llm-token"},
      "header": "x-api-key"
    }
  }
}
```

ゲートウェイのホストが私的アドレスにあるなら、clam.json の最上位の私的アドレスのホストの一覧（`claude/token-sources-bd6ec9` で作っている。上の例では `privateHosts` と仮に書いた）に入れる。`gateway` は何も足さない。

## モデルへの経路

どの種類でも、エージェント VM に本物の資格情報は入らない。VM の Claude Code は代わりの値（`in-the-gateway`）を送り、ゲートウェイ VM がそれを本物に置き換える。

### エージェント VM に入るもの

| | anthropic | vertex | gateway |
| --- | --- | --- | --- |
| 代わりの値 | `ANTHROPIC_API_KEY`、プランなら `CLAUDE_CODE_OAUTH_TOKEN` | なし | `header` が `Authorization` なら `ANTHROPIC_AUTH_TOKEN`、`x-api-key` なら `ANTHROPIC_API_KEY`、ほかの名前なら `ANTHROPIC_AUTH_TOKEN` |
| 経路の環境変数 | なし | `CLAUDE_CODE_USE_VERTEX=1`、`CLAUDE_CODE_SKIP_VERTEX_AUTH=1`、`ANTHROPIC_VERTEX_PROJECT_ID`、`CLOUD_ML_REGION` | `ANTHROPIC_BASE_URL` |
| 空にする経路の環境変数 | `CLAUDE_CODE_USE_VERTEX`、`CLAUDE_CODE_USE_BEDROCK`、`CLAUDE_CODE_USE_FOUNDRY`、`ANTHROPIC_BASE_URL`、`ANTHROPIC_VERTEX_BASE_URL` | anthropic の列から `CLAUDE_CODE_USE_VERTEX` を除いたもの | anthropic の列から `ANTHROPIC_BASE_URL` を除いたもの |
| ゲートウェイが足すもの | 今のまま（x-api-key、Bearer、または両方） | `Authorization: Bearer <gcloud のトークン>` | `header` に本物の値 |
| rule | 今のまま | 下の「vertex の rule」 | 下の「gateway の rule」 |

どの種類でも次も入れる。今の `spec.Env` にあるもの。

- `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`
- `DISABLE_UPDATES=1`
- `USE_BUILTIN_RIPGREP=0`

経路の環境変数と上の 3 つ（あわせて「clam の環境変数」と呼ぶ）は、VM のプロセスの環境と、managed settings の `env` の両方に入れる。Claude Code は settings の `env` をプロセスの環境より優先し、managed settings はどの settings よりも優先する。だから、プロジェクトの `.claude/settings.json` やユーザーの settings が経路を変えることはない。空にするものは `""` を入れる（Claude Code の文書が、シェルの値を消す方法として示している）。

`ANTHROPIC_API_KEY` を使う種類では、今と同じく `~/.claude.json` の `customApiKeyResponses` で代わりの値を承認済みにしておく。`ANTHROPIC_AUTH_TOKEN` には承認の確認がない。

`--disallowedTools WebSearch,WebFetch` は今のまま全種類に付ける。

### vertex の rule

ホストはリージョンで決まる。

| `region` | ホスト |
| --- | --- |
| `global` | `aiplatform.googleapis.com` |
| `us`、`eu` | `aiplatform.us.rep.googleapis.com`、`aiplatform.eu.rep.googleapis.com` |
| それ以外 | `<region>-aiplatform.googleapis.com` |

`region` は `^[a-z]+(-[a-z]+[0-9]+)?$` に合うものだけ受け付ける。

rule は 1 つ。

```go
policy.Rule{
	Host:       host,
	Methods:    []string{"POST"},
	PathPrefix: "/v1/projects/" + project + "/locations/" + region + "/publishers/anthropic/models",
	Credential: "clam-vertex",
}
```

資格情報 `clam-vertex` は `policy.Bearer`。`project` は `[a-z][a-z0-9-]{4,28}[a-z0-9]`（Google Cloud のプロジェクト ID の形）に合うものだけ受け付ける。`/` や `%` は入らないので、パスの前方一致を越えない。

Claude Code が使う per-model のリージョン（`VERTEX_REGION_CLAUDE_*`）は使わない。clam はそれらを空にし、すべてのモデルが `region` の 1 つのホストに行く。

### vertex のトークン

`host/provider/vertex` の `Source` は、`credential-sources.md` の「ホストのコマンド」の出どころ。

- `gcloud auth print-access-token` を `/` で動かす。出力の前後の空白を除いたものが値。空ならエラー。
- 最初の 1 回はサンドボックスを作る前に動かし、stderr をユーザーに見せる（再ログインの案内が届くように）。後の更新は自分のセッション（Setsid）で動かし、1 分で切る。
- gcloud は期限を出力しない。また、手元にあるまだ使えるトークンを返すことがあるので、得た値の残りは 1 時間より短いことがある。そこで期限は「得た時刻 + 10 分」とし（apiKeyHelper と同じ決まった時間ごとの更新）、`Ahead` は 0 にする。拒まれたら、すぐ取り直す。
- `holdSeconds` は付けない。Claude API の鍵と同じく、401 は Claude Code に返り、Claude Code が送り直す。
- 更新の失敗（gcloud の再ログインが要る、など）は、続けての最初の 1 回だけユーザーに見せる。

### ゲートウェイの Vertex の検査

今、ゲートウェイは `*aiplatform.googleapis.com` をすべて拒む（`guest/gateway/acting.go` の `modelAPIHosts`）。これを次のように変える。

- `modelAPIHosts` から Vertex のホストを外し、Vertex のホストの正規表現 `vertexHosts` を別に持つ。`^(([a-z0-9-]+-)?aiplatform\.googleapis\.com|aiplatform\.[a-z]+\.rep\.googleapis\.com)$`。今の正規表現は `aiplatform.us.rep.googleapis.com` の形に合わず、拒んでいないので、それもここで塞ぐ。
- `actingCheck` は、ホストが `vertexHosts` に合えば、どの rule や grant で通るかに関わらず `checkVertexEndpoint` を返す。`api.anthropic.com` と同じ扱いで、clam.json の rule が先に合っても検査は飛ばせない。

`checkVertexEndpoint(host)` が通すもの:

- メソッドは POST、クエリはなし。
- パスは `^/v1/projects/([^/]+)/locations/([^/]+)/publishers/anthropic/models/([^/:]+):(rawPredict|streamRawPredict)$`。モデル名が `count-tokens` なら `rawPredict` だけ。
- パスの location がホストと合う。`aiplatform.googleapis.com` なら `global`、`aiplatform.<r>.rep.googleapis.com` なら `<r>`、`<r>-aiplatform.googleapis.com` なら `<r>`。
- 本文は Messages API の検査（`checkMessages`）と同じ読み方で読む。違うのは許すフィールドだけで、`model` を除き、`anthropic_version` を足す。Vertex ではモデルをパスで名指しする。

ほかのパス（Gemini などほかの publisher、エンドポイント、Agent Engine など）は拒む。server-side のツール（`web_search` など、`type` が `custom` でないツール）と `mcp_servers` などのフィールドは、`checkMessages` が今と同じく拒む。

`checkMessages` は、許すフィールドの一覧を引数に取る `checkMessagesBody(req, fields)` に分け、Messages API と Vertex がそれぞれの一覧で呼ぶ。

どのプロジェクトに届くかを決めるのは rule と資格情報で、検査はパスの形とホストとの一致だけを見る。

### gateway の rule

`baseUrl` のホストを `host`、パスを `base`（末尾の `/` は除く）とする。

| メソッド | パス | 種類 |
| --- | --- | --- |
| POST | `base + "/v1/messages"` | `messagesApi: true` |
| POST | `base + "/v1/messages/count_tokens"` | `messagesApi: true` |
| HEAD | `base + "/api/hello"` | 普通の rule。Claude Code の接続確認 |

どれにも資格情報 `clam-claude-gateway` を付ける。付け方は `header` が `Authorization` なら `policy.Bearer`、それ以外は `policy.Header`。

`ANTHROPIC_CUSTOM_HEADERS` は使わない。`header` がほかの名前のとき、Claude Code は `Authorization: Bearer in-the-gateway` も送る。代わりの値なので、会社のゲートウェイに届いても害はない。

`baseUrl` が `api.anthropic.com` や Vertex のホストなら読み込みで拒む。それらは別の種類で扱う。

## managed settings

チームに MDM も claude.ai の Team や Enterprise もないので、server-managed settings は使えない。clam が managed settings を作って渡す。

### 作り方

`host/harness/claude` がサンドボックスを始めるたびに、1 つの `managed-settings.json` を作る。

1. `claude.managedSettings` のファイルを JSON のオブジェクトとして読む。なければ `{}`。
2. 次のキーがあれば、読み込みで拒む。ホストで動くはずのコマンドや、別の経路の資格情報を VM で動かすことになるため。
   - `apiKeyHelper`、`awsAuthRefresh`、`awsCredentialExport`、`gcpAuthRefresh`、`customHeadersHelper`、`otelHeadersHelper`
   - `permissions.disableBypassPermissionsMode`。clam は `--dangerously-skip-permissions` で動かす（VM が境界）。これがあると Claude Code はそのフラグを無視し、`-p` では止まる。
3. `env` に clam の環境変数を入れる。同じキーがファイルにあれば clam の値で上書きし、上書きしたキーを 1 度ユーザーに知らせる。`VERTEX_REGION_CLAUDE_` で始まるキーも同じく `""` にする。

これで、managed settings と ゲートウェイの rule が別の場所を指すことはない。

clam.json の `env`（エージェントのプロセスの環境）に clam の環境変数と同じキーがあれば、読み込みで拒む。

### 置き場所

エージェントの root の `/etc/claude-code/` に、読み取り専用で置く。中身は `managed-settings.json` だけ。

ファイル 1 つではなくフォルダごと読み取り専用にする。Claude Code は同じフォルダの `managed-settings.d/*.json`、`managed-mcp.json`、`CLAUDE.md` も managed として読むので、エージェントがそこに書けてはいけない。

### 読み取り専用の入れ子のマウント

今の `confine.Root.ReadOnly` は最上位のフォルダしか取らない。`/etc` は overlay で、upper の中のフォルダの写しはすべてエージェントの uid が持つ（`prepareLayer`）。だから `/etc/claude-code` をただ置いただけでは、エージェントが名前を変えたり消したりして、自分の `managed-settings.json` を置ける。

`confine.Root` に入れ子の読み取り専用のバインドを足す。

```go
// Bind は VM の From を、root の中の To に読み取り専用で見せる。
type Bind struct{ From, To string }

type Root struct {
	// ...今のフィールド
	// Binds は overlay の上に重ねる読み取り専用のフォルダ。
	Binds []Bind
}
```

決まり:

- `To` は絶対パスで、`..` を含まず、overlay の下にある（最上位のフォルダそのものは `ReadOnly` を使う）。`notOverlaid`（`/dev`、`/proc`、`/run`、`/sys`、`LayerRoot`）の下は不可。`From` は root の外のフォルダ。
- `enterRoot` で、overlay をすべてマウントした後、pivot_root の前にバインドする。
  1. root の中の `To` の親をたどり、どれもシンボリックリンクでないことを確かめる（`openat2` の `RESOLVE_NO_SYMLINKS`）。
  2. `To` がなければ init（root ユーザー）が作る。overlay の upper に、root が持つフォルダとしてできる。
  3. `MS_BIND` の後、`MS_REMOUNT|MS_BIND|MS_RDONLY|MS_NOSUID|MS_NODEV|MS_NOEXEC` で読み取り専用にする。
- マウントポイントは、同じマウント名前空間の中では rename も rmdir もできない（`EBUSY`）。エージェントには `CAP_SYS_ADMIN` がなく、ユーザー名前空間も作れないので（`DenyUserNamespaces`、seccomp）、umount もマウントし直しもできない。中のファイルは読み取り専用のマウントなので書けない（`EROFS`）。

ホストからの渡し方は、`sandbox.Spec` に読み取り専用のフォルダを足して一般にする。

```go
// ReadOnlyDir はホストのフォルダを、エージェントに読み取り専用で見せる。
type ReadOnlyDir struct {
	From string // ホストのフォルダ。サンドボックスを始めるときに写す
	Path string // エージェントの root でのパス
}

type Spec struct {
	// ...
	ReadOnlyDirs []ReadOnlyDir
}
```

ホストは各フォルダを VM の `/clam/ro/<番号>/` に写し（`/clam` はすでにエージェントに読み取り専用）、`policy.Agent` の `Process.Binds` に `{From: "/clam/ro/<番号>", To: Path}` を入れる。agent-init はそれを `confine.Root.Binds` に渡す。MCP サーバーの root には渡さない。

### これが守るもの、守らないもの

守るもの:

- エージェントと、プロンプトインジェクションを受けた Claude Code が、managed settings を書き換えたり、別の managed settings を足したりすること。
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
| `commands/` | そのまま |
| `agents/` | そのまま |
| `skills/` | そのまま |

写さないもの:

| もの | 理由 |
| --- | --- |
| `projects/` | 他のプロジェクトの会話の記録と自動メモリ。VM に入れば、許された経路のどれかで外に出うる |
| `history.jsonl` | 他のプロジェクトで打ったプロンプト。同上 |
| `todos/` | 他の会話の作業。同上 |
| `.credentials.json` | ログインの資格情報。VM には本物の資格情報を入れない |
| `~/.claude.json` | アカウントの情報とプロジェクトごとの状態。ユーザースコープの MCP サーバー（stdio）は、VM で動けばエージェントの uid で動き、送り主として分かれない。VM の `~/.claude.json` は今と同じく `startScript` が作る |
| `plugins/` | 入れたプラグインは marketplace から取り直すもので、ネットワークが要る |

上の表にないもの（`rules/`、`output-styles/`、`keybindings.json` など）も写さない。足すかは未決。

### 写し方

- ホストの `host/harness/claude` が、写すものを集めたフォルダを作り、`ReadOnlyDir` として `/etc/clam/claude-config` に置く。
- エージェントの `startScript` が、Claude Code を始める前に、写すものの名前ごとに `$HOME/.claude/<名前>` を消してから `/etc/clam/claude-config/<名前>` を写す。ホストにないものは VM からも消える。エージェントの uid で写すので、持ち主はエージェント。
- エージェントが写しを変えてもよい。次に始めるときに上書きされる。`commands/` などにエージェントが足したものも消える。
- `$HOME/.claude/projects/` は消さない。`-continue` がサンドボックスの中の会話を使う。
- ホストの側では、シンボリックリンクはたどる（dotfiles のリポジトリからリンクすることが多いため）。普通のファイルとフォルダのほかは飛ばす。合わせて 64 MiB、1 万ファイルを超えたら、どの項目かを言ってサンドボックスを始めない。

### settings.json から除くキー

ホストでしか意味がないキーを除き、残りはそのまま写す。Claude Code にキーが増えても、そのまま渡る。

| キー | 理由 |
| --- | --- |
| `apiKeyHelper` | ホストの clam がすでに動かしている（`host/harness/claude/helper.go`）。VM には本物の鍵の出どころがない |
| `awsAuthRefresh`、`awsCredentialExport`、`gcpAuthRefresh`、`customHeadersHelper`、`otelHeadersHelper` | ホストの資格情報を得るコマンド |
| `hooks` | 下の「hooks」 |
| `statusLine`、`fileSuggestion` | ホストのスクリプトを指すコマンド。写さないファイルを指していることが多い |
| `enabledPlugins`、`extraKnownMarketplaces` | `plugins/` を写さない。marketplace を取りに行けば、ゲートウェイに拒まれるだけ |
| `forceLoginMethod`、`forceLoginOrgUUID` | VM ではログインしない |
| `env` の clam の環境変数、`VERTEX_REGION_CLAUDE_*` | 経路は clam が決める。managed settings が上書きするので効かないが、紛らわしいので除く |

`env` のほかのキー、`permissions`、`model` などは写す。

### hooks

ユーザーの settings.json の `hooks` は写さない。

- ホストのために書かれたもの（macOS の通知、ホストのパス、ホストにしかないコマンド）が多い。VM で失敗すると、終了コード 2 のものはツールを止める。
- 安全のために除くのではない。VM の hooks はエージェントの uid で動き、エージェントにできること以上はできない。

サンドボックスの中で動かしたい hooks は、チームの managed settings に書く。VM のために書かれたものだけが動く。

## 部品と置き場所

| 置き場所 | 1 つの仕事 |
| --- | --- |
| `host/provider/anthropic` | Claude API と、Messages API の形で話す会社のゲートウェイへの rule と資格情報。今の `Key` と、新しい `Gateway{BaseURL, Header}` |
| `host/provider/vertex`（新） | Vertex の rule と資格情報、region からホストを決めること、gcloud のトークンの `Source` |
| `host/harness/claude` | Claude Code を動かすこと。provider から VM の環境変数と代わりの値を決める、managed settings を作る、`~/.claude` の写しを作る、コマンドを組む |
| `cmd/clam` | clam.json の `claude` を読み、`union` で provider を選び、スキーマに出す |
| `host/sandbox` | `Spec.ReadOnlyDirs` を VM に渡す |
| `guest/gateway/acting.go`、`messages.go` | Vertex のホストを検査する。`checkMessagesBody` を Messages API と Vertex で分け合う |
| `guest/confine` | `Root.Binds` で、入れ子のフォルダを読み取り専用で見せる |
| `guest/agent/init` | `policy.Agent` の `Binds` を `confine.Root` に渡す |

`host/harness/claude` は provider を次の形でだけ知る。

```go
// Provider は Claude Code がモデルに届く経路。
type Provider interface {
	// Apply は spec に rule と資格情報、更新する出どころを足す。
	Apply(spec *sandbox.Spec) error
	// Env はエージェント VM と managed settings の env に入れる経路の環境変数。
	// 空にするものは "" で入る。
	Env() map[string]string
}
```

`anthropic.Key`、`anthropic.Gateway`、`vertex.Account` がこれを満たす。どの provider を作るかは `cmd/clam` が clam.json から決める。

## テストと確認

| 部品 | テスト |
| --- | --- |
| `guest/gateway` | `checkVertexEndpoint` の表のテスト: 3 つのホストの形と location の一致・不一致、`rawPredict`、`streamRawPredict`、`count-tokens:rawPredict`、`count-tokens:streamRawPredict` の拒否、ほかの publisher、クエリ、GET、`anthropic_version` を通し `model` と `mcp_servers` と server-side のツールを拒む本文。grant で通るリクエストにも検査がかかること。`aiplatform.us.rep.googleapis.com` が検査なしに通らないこと。`fuzz_test.go` に Vertex の本文を足す |
| `guest/confine` | `Bind` の決まり（絶対パス、最上位、`notOverlaid`、シンボリックリンク）の単体テスト |
| `guest/agent/vmtest` | VM テスト: エージェントとして `/etc/claude-code` の rename、rmdir、中のファイルの書き込み・削除・新しいファイルが失敗する（`EBUSY`、`EROFS`）。`/etc/claude-code.new` を作って rename で差し替えることも失敗する。umount と mount が `EPERM`。中身がホストの書いたものと同じ。`/etc` のほかの場所には書ける |
| `host/provider/vertex` | region からホストと rule。project と region の形の拒否。偽の `gcloud` を `PATH` に置いた `Source` のテスト: 空白の除去、空の出力、終了コード、1 分で切ること、拒まれた値と同じ値が返ればエラー |
| `host/provider/anthropic` | `Gateway` の rule（`base` 付きのパス、3 つの rule）、ヘッダの種類と付け方、`baseUrl` の拒否 |
| `host/harness/claude` | managed settings: clam の環境変数が勝つこと、拒むキー、`VERTEX_REGION_CLAUDE_*`。settings.json から除くキー。写すものと写さないもの、シンボリックリンク、上限。provider ごとの VM の環境変数と代わりの値を固定したテスト |
| `cmd/clam` | 3 種類の読み込みと、ほかの種類のフィールドの拒否。clam.json の `env` と clam の環境変数の衝突。`TestSchemaPinned` |
| `host/sandbox/vmtest` | VM テスト: 本物の `claude -p` を vertex の種類で動かし、ゲートウェイの先に置いた偽の Vertex のサーバーが、正しいパスと `Authorization: Bearer` と本文を受けること。gateway の種類でも同じ。監査の記録に、期待しない拒否がないこと |

手で確かめること（CI ではしない）: チームの Vertex のプロジェクトで `clam claude -config …` を動かし、会話ができること。`clam log` で、拒否が fast mode の確認（`api.anthropic.com`）など予想したものだけであること。

## 作る順番と待つもの

| 順 | 何を | 待つもの |
| --- | --- | --- |
| 1 | `confine.Root.Binds`、`sandbox.Spec.ReadOnlyDirs`、VM テスト | なし |
| 2 | ゲートウェイの Vertex の検査と `vertexHosts` | なし |
| 3 | clam.json の `claude`（`provider` は `anthropic` だけ）、managed settings、`~/.claude` の写し | `claude/rule-presets-6f9155`（`union`、スキーマ）が main に入ること。1 |
| 4 | `vertex` | `claude/token-sources-bd6ec9`（出どころの枠組み、ホストのコマンドの出どころ）。2、3 |
| 5 | `gateway` | `claude/token-sources-bd6ec9`（上に加え、最上位の私的アドレスのホストの一覧）。3 |
| 6 | `docs/config.md` に `claude` を足す | 3〜5 |

1 と 2 は互いに関わらず、どちらの枝も待たない。それでも作り始めるのは、2 つの枝が main に入ってからにする（同じファイル、`acting.go` や `config.go` に触れるため）。

## Claude Code の文書で確かめられなかったこと

code.claude.com で確かめた。次は文書から確かめられなかったので、VM テストと手での確認で見る。

- `CLAUDE_CODE_SKIP_VERTEX_AUTH=1` のとき、Claude Code が `Authorization` を何も付けずに送るのか。付けるなら、ゲートウェイが置き換えるので問題はない。
- Vertex で本文に `model` を入れないこと、`anthropic_version` を入れること。Anthropic の SDK の Vertex 用クライアントの動きから決めた。
- Vertex で `count-tokens:rawPredict` を使うか、起動時のモデルの確認がどのパスを呼ぶか。
- apiKeyHelper の出力が `/v1/messages` でどのヘッダに入るか（今の実装は両方に付ける）。
- gateway の種類で、`/api/claude_code/settings` のようなパスを `ANTHROPIC_BASE_URL` の下に取りに行くか。行けば rule がないので拒まれ、監査の記録に残る。
- settings の `env` に `""` を入れたとき、Claude Code がそれを「ない」と同じに扱うか。文書は、シェルの `CLAUDE_CODE_USE_VERTEX` を消す方法としてだけ書いている。
- fast mode の確認は、ゲートウェイの種類でも `api.anthropic.com` に行くと文書にある。vertex と gateway では rule がないので拒まれる。それで Claude Code が困らないか。

## 未決（ユーザーに聞くこと）

1. gcloud のトークンを `gcloud config config-helper --format=json` から取れば、`token_expiry` で期限が分かり、10 分ごとに動かさずに済む。こちらに替えてよいか。
2. gcloud のアカウントや、サービスアカウントのなりすまし（`--impersonate-service-account`）を clam.json で選べるようにするか。今は gcloud で選ばれているものを使う。
3. モデルごとにリージョンを変える（`VERTEX_REGION_CLAUDE_*`）必要があるか。あるなら、リージョンごとに rule を足す。
4. チームのファイルの `permissions.disableBypassPermissionsMode` は拒む。サンドボックスの中でも許可を聞きたいなら、`--dangerously-skip-permissions` を付けない動きを足す。要るか。
5. `-config` を付けなくても、決まった場所（たとえば `~/.config/clam/clam.json`）のチームの clam.json を読むか。チームに配るなら、毎回 `-config` を付けるのは手間。
6. `~/.claude` から `rules/`、`output-styles/`、`keybindings.json` も写すか。
7. ユーザーの hooks を写さないことでよいか。VM で動くことが分かっているものだけ写す、という選び方もある。
8. チームの `CLAUDE.md` を `/etc/claude-code/CLAUDE.md`（managed の CLAUDE.md）として配りたいか。同じ読み取り専用のフォルダに置ける。
9. gateway の `header` がほかの名前のとき、`Authorization: Bearer in-the-gateway` も会社のゲートウェイに届く。会社のゲートウェイがそれを拒むなら、ゲートウェイ VM で取り除く必要がある。
