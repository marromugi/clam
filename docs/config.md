# clam.json の構造

`clam.json` は、サンドボックスが何で、どこへ届いてよいかを書くファイル。読み手は `cmd/clam/config.go` と `cmd/clam/stdio.go`。

## どの clam.json を読むか

`clam run`、`clam claude`、`clam agy`、`clam login`、`clam logout`、`clam approve` は同じ順で選ぶ（`cmd/clam/locate.go`）。

1. `-config file` があればそのファイル。`-config ''` なら読まない。
2. `-dir folder` があれば `folder/clam.json`。
3. `-repo name` があれば、今いる git のチェックアウトの origin（`git remote get-url origin`、git が取ってくる先）が `name` のリポジトリ（`clam.json` の `repo` のホストで比べる）のときだけ、その一番上の `clam.json`、なければ `./clam.json`。origin が別のリポジトリ、origin がない、チェックアウトの外、のどれかで読むはずの `clam.json` があれば、理由を言って失敗する。チェックアウトはフォルダだけで決め、`GIT_DIR`、`GIT_WORK_TREE` などのチェックアウトを指す変数は git に渡さない。Command Line Tools のない Mac の `/usr/bin/git` は git がないものとして扱う。
4. それ以外は `./clam.json`。
5. 2〜4 のファイルがなければ `clam.json` なしで動く。`clam run` は `image` が要るので失敗する。

`clam resume` は、作ったときに選んだファイルを読み直す。

サンドボックスを始める前に、選んだ `clam.json` の中身が承認済みかを確かめる。承認していない中身なら、端末では差分を見せて聞き、`-p` や端末のないときは `clam approve -config <パス>` を言って失敗する。サンドボックスは、確かめたときに読んだバイトから作る。何が変更にあたるか、承認の置き場所は [team-config.md](team-config.md#承認)。

## 読み方の決まり

- JSON の値は 1 つだけ。知らないフィールドがあると読み込みは失敗する（綴り間違いで rule や上限が黙って抜けないように）。
- 書いてないフィールドは既定値になる。必須は `image` だけで、`clam claude` と `clam agy` ではそれも既定のイメージがある。
- 資格情報の値はファイルに書かない。`fromEnv` が名指す clam 自身の環境変数か、各自のキーチェーン（`clam login`）から読み、値はゲートウェイ VM にだけ渡る。エージェントにも MCP サーバーにも見えない。

## エディタで使う

`clam schema` が、使っている clam に合う `clam.json` の JSON Schema（draft-07）を書き出す。`clam.json` の隣に置いて `$schema` で指すと、VS Code などのエディタがフィールドの補完と形の確認をする。

```sh
clam schema > clam.schema.json
```

`clam.json` の先頭に `"$schema": "./clam.schema.json"` を書く。clam は `$schema` を読み飛ばす。ファイルに書きたくなければ、エディタの設定（VS Code なら `json.schemas`）で `clam.json` に結び付けてもよい。

スキーマは Go の型から作り、`cmd/clam/schema/clam.schema.json` に置いてバイナリに埋め込む。preset のファイルのスキーマは `cmd/clam/schema/preset.schema.json` で、`cmd/clam/presets` の各ファイルが `$schema` で指している。型を変えたら `go test ./cmd/clam -run TestSchemaPinned -update` で書き直す。スキーマは編集の助けで、受け付けるかどうかを決めるのは clam の検査（このページの「拒否されるもの」）。スキーマが通しても clam が拒否するもの（重複した資格情報の名前、資格情報と rule のホストの食い違いなど）がある。

`mcpServers` の各サーバーは `type` で種類が決まり、その種類のフィールドしか書けない。スキーマでは `type` ごとの `if`/`then` で書いてあり、種類に無いフィールドはスキーマでも誤りになる。

## 全体

```json
{
  "$schema": "./clam.schema.json",
  "image": "alpine:3.22",
  "memoryMiB": 4096,
  "pidsMax": 1024,
  "env": {"LANG": "C.UTF-8"},
  "repo": {"host": "github.com", "kind": "github", "token": {"fromEnv": "GITHUB_TOKEN"}},
  "rules": [
    {"host": "registry.npmjs.org", "methods": ["GET"], "pathPrefix": "/"}
  ],
  "presets": [{"name": "github-read", "credential": "github-api"}],
  "credentials": [
    {"name": "github-api", "host": "api.github.com", "kind": "bearer", "fromEnv": "GITHUB_READ_TOKEN"}
  ],
  "allow": {"urls": ["https://example.com/guide"], "hosts": ["docs.example.com"]},
  "mcpServers": {
    "docs": {"type": "http", "url": "https://mcp.docs.example.com/mcp", "tools": ["search_docs"], "token": {"fromEnv": "DOCS_MCP_TOKEN"}},
    "linear": {"type": "http", "url": "https://mcp.linear.app/mcp", "tools": ["list_issues"], "oauth": {}},
    "tracker": {
      "type": "stdio", "command": "tracker-mcp", "args": ["--stdio"],
      "rules": [{"host": "tracker.example.com", "methods": ["GET", "POST"], "pathPrefix": "/api"}],
      "credentials": [{"name": "tracker", "host": "tracker.example.com", "kind": "bearer", "fromEnv": "TRACKER_TOKEN"}]
    }
  }
}
```

| フィールド | 型 | 既定 | 中身 |
| --- | --- | --- | --- |
| `$schema` | 文字列 | なし | エディタが使う JSON Schema。clam は読み飛ばす |
| `image` | 文字列 | `clam run` はなし（必須）。`clam claude` は `clam-claude:latest`、`clam agy` は `clam-antigravity:latest` | エージェント VM のイメージ。`/bin/sh`、CA 証明書、コマンドが使うものが入っていること |
| `env` | 文字列→文字列 | `PATH` は標準のもの、`HOME` は `/home/agent` | エージェントの環境変数。名前に `=` と NUL は使えない。`clam claude` では、clam が Claude Code に決める変数（`ANTHROPIC_BASE_URL`、`CLAUDE_CODE_USE_VERTEX` など）と鍵の代わりの値の変数（`ANTHROPIC_API_KEY` など）は書けない |
| `pidsMax` | 整数 | 1024 | エージェントのプロセス数の上限 |
| `memoryMiB` | 整数 | 4096 | エージェントのメモリの上限 |
| `repo.host` | 文字列 | `github.com`（`kind` が `gitlab` なら `gitlab.com`） | `-repo` のリポジトリがあるホスト。小文字で、ポートは書けない |
| `repo.kind` | 文字列 | `host` から決まる | `github` か `gitlab`。トークンの送り方（Basic の `x-access-token` か `oauth2`）、`-repo` を `group/sub/name` と入れ子にできるか（`gitlab` だけ）、キーチェーンでの名前が決まる。`github.com` と `gitlab.com` 以外のホストでは必須 |
| `repo.token` | [repo.token](#repotoken) | `{"from": "keychain"}` | `-repo` の clone と push に使うトークンの出どころ |
| `privateHosts` | 文字列の配列 | なし | ゲートウェイが私的アドレス（10/8、172.16/12、192.168/16、fc00::/7）でも届いてよいホスト。どの rule・`allow`・`repo` のリクエストでも同じ。書かなければどのホストも公開アドレスにしか届かず、`repo.host` も自動では入らない。小文字でドットを含むホスト名で、末尾のドット・ポート・`*`・IP アドレスは書けない。ループバック、リンクローカル、マルチキャストなどは書いても届かない。詳しくは [private-hosts.md](private-hosts.md) |
| `rules` | [rule](#rule) の配列 | なし | エージェントが送ってよいリクエスト |
| `presets` | [preset](#presets) の配列 | なし | clam に入っている rule の組を名前で足す。`rules` の後に入る |
| `credentials` | [credential](#credential) の配列 | なし | ゲートウェイがリクエストに足す資格情報 |
| `allow.urls` | 文字列の配列 | なし | エージェントが GET と HEAD をしてよい URL 1 つずつ |
| `allow.hosts` | 文字列の配列 | なし | エージェントが https で GET と HEAD をしてよいホスト全体（ポートは 443 だけ、サブドメインは含まない） |
| `mcpServers` | 名前→[MCP サーバー](#mcpservers) | なし | エージェントのハーネスに教える MCP サーバー |
| `tools` | 文字列の配列 | なし | エージェントがイメージの中で使う [tool](../README.md#tools) の名前（`glab`、`gcloud`）。tool ごとに、その provider の rule と資格情報が足される。`glab` のトークンは環境変数・キーチェーン・入力の順に探し、`gcloud` はこの Mac の gcloud のアカウント・プロジェクト・トークンを使う |
| `gcloud.apis` | 文字列の配列 | なし | `gcloud` が呼んでよい Google Cloud の API。ホスト `<name>.googleapis.com` の `<name>` で書く。`tools` に `gcloud` がある時は 1 つ以上必須 |
| `claude` | [claude](#claude) | なし | `clam claude` が Claude Code に渡すもの。`clam run` と `clam agy` は読み飛ばす |

## rule

1 つの rule は、1 つの送り主に 1 種類のリクエストを許す。リクエストはどれかの rule か、`allow` で許した URL・ホストに合えば送られ、どれにも合わなければ拒否される。最初に合った rule が送り方を決める。ハーネス（`clam claude` など）が足す rule は、`clam.json` の rule より前に入る。

| フィールド | 型 | 中身 |
| --- | --- | --- |
| `host` | 文字列 | ホスト名か IP アドレス。小文字で、完全一致 |
| `methods` | 文字列の配列 | 大文字の HTTP メソッド。1 つ以上 |
| `pathPrefix` | 文字列 | `/` で始まるパス。それ自身とその下に合う（`/repos` は `/repos/x` に合い、`/reposx` には合わない）。`/` はすべてに合う |
| `scheme` | 文字列 | `https`（既定）か `http` |
| `credential` | 文字列 | 足す資格情報の名前。その資格情報の `host` と同じホストで、https のこと |
| `resultLinks` | 文字列の配列 | 検索 API の JSON 応答で結果のリンクがある場所（`web.results[].url` のように）。そこにある URL を GET できるようになる。問い合わせをそのまま返すフィールドを書くと、エージェントが自分で好きな URL を許せてしまう |
| `gitPush` | 真偽 | git push の rule にする。メソッドは POST だけ、パスは `git-receive-pack` で終わること。ゲートウェイが読めない push は拒否する |
| `messagesApi` | 真偽 | Claude Messages API の rule にする。POST だけ。API 側に取得・呼び出し・実行をさせるリクエストは拒否する |
| `geminiApi` | 真偽 | Gemini API の generateContent の rule にする。POST だけ。API 側に検索・取得・実行をさせるリクエストや、自前のキーを含むリクエストは拒否する |
| `mcp` | 真偽 | MCP の Streamable HTTP の rule にする。パスは完全一致。メソッドは POST と、必要なら GET と DELETE |
| `tools` | 文字列の配列 | `mcp` の rule で呼んでよいツール |

送り主（`sender`）は書かない。`rules` ならエージェント、stdio の MCP サーバーの `rules` ならそのサーバーになる。`gitPush`・`messagesApi`・`geminiApi`・`mcp` は 1 つの rule に 1 つまで。

## presets

clam に入っている rule の組を名前で使う。中身は `rules` と同じ形の JSON で、`cmd/clam/presets/<name>.json` にあり、clam のバイナリに埋め込まれている（実行時に取りに行かない）。`clam.json` と同じ読み方で読み、展開した rule がそのままゲートウェイに渡り、監査記録にも残る。

| フィールド | 型 | 中身 |
| --- | --- | --- |
| `name` | 文字列 | preset の名前 |
| `credential` | 文字列 | preset の rule すべてに足す資格情報の名前（`credentials` の `name`）。なければ資格情報なし |

preset の中で置き換わるのは `{repo}` だけで、`-repo` の owner/name になる。`{repo}` を使う preset は、`-repo` がないか、`-repo` が `github.com` の GitHub のリポジトリでないと読み込みで失敗する。preset 自身は資格情報を名指さない。

名前が許す範囲は広げない。広げる時は別の名前にする。読むだけ（GET）のものだけを入れている。`-repo owner/name` で展開した rule は `cmd/clam/testdata/presets/<name>.json` に固定してあり、preset を変えるとそこに差分が出る（`go test ./cmd/clam -run TestPresetsPinned -update` で書き直す）。

| 名前 | 許すもの |
| --- | --- |
| `github-read` | `api.github.com` への GET。`/repos/{repo}/` の下の `issues`・`pulls`・`commits`・`check-runs`・`actions/runs`（issue、PR、そのコメントとレビュー、コミットとその check run、check run、Actions の run とその job）。ログのダウンロードは別ホストへのリダイレクトで返るので届かない。公開リポジトリなら資格情報は要らない。非公開なら読めるトークンを `{"name": "github-api", "host": "api.github.com", "kind": "bearer", "fromEnv": "GITHUB_READ_TOKEN"}` のように書いて `credential` で指す |

## repo.token

どれか 1 つの形で書く。

| 形 | 出どころ |
| --- | --- |
| `{"from": "keychain"}`（書かない時も同じ） | `GITHUB_TOKEN` か `GITLAB_TOKEN`（`github.com` と `gitlab.com` のリポジトリだけ）、なければキーチェーン（`clam login repo owner/name` が置く。名前は `github owner/name`、`gitlab group/name`。`github.com` と `gitlab.com` 以外ならホストが名前の前に付く）、それもなく push するなら聞く |
| `{"fromEnv": "VAR"}` | clam 自身の環境変数 `VAR`。空や未設定なら読み込みは失敗する |
| `{"from": "git-credential"}` | この Mac の git の資格情報ヘルパー（gh、glab、osxkeychain など）が `https://<host>/<name>.git` に返すもの（`git credential fill`）。ヘルパーが期限（`password_expiry_utc`）を返す時だけ、期限の前に取り直し、ホストが 401 を返した fetch と push を新しい値が来るまで最大 240 秒止める。返さなければサンドボックスを始める時に 1 回取るだけ |

## credential

| フィールド | 型 | 中身 |
| --- | --- | --- |
| `name` | 文字列 | rule の `credential` から指す名前。サンドボックスの中で重複しないこと |
| `host` | 文字列 | 送ってよい唯一のホスト（https）。小文字 |
| `kind` | 文字列 | 付け方。下の表 |
| `user` | 文字列 | `basic` のユーザー名。`:` は使えない。`basic` 以外では書かない |
| `header` | 文字列 | `header` と `header-and-bearer` のヘッダー名（英数字と `-`）。それ以外では書かない |
| `fromEnv` | 文字列 | 値を持つ clam 自身の環境変数。空や未設定なら読み込みは失敗する。書かなければキーチェーンの `credential <name> <host>`（`clam login credential <name>` が置く）、それもなければ聞く。書かないなら、名前に空白がなく、名前とホストが英数字、空白、`. _ / -` だけであること |
| `holdSeconds` | 整数 | 書けない（0 でも読み込みは失敗する）。401 で待たせる秒数は、clam が値を更新する資格情報にだけ clam が付ける |

| `kind` | 付け方 |
| --- | --- |
| `bearer` | `Authorization: Bearer <値>` |
| `basic` | `Authorization: Basic <user:値>`（git 向け） |
| `header` | `<header>: <値>` |
| `header-and-bearer` | 両方（Claude Code の apiKeyHelper の形） |

1 つの資格情報は 1 つの送り主のもの。エージェントの rule と MCP サーバーの rule で同じ資格情報は使えない。

## mcpServers

キーはサーバーの名前で、エージェントのハーネスにはこの名前で教える。`type` で 2 種類に分かれ、片方のフィールドをもう片方に書くと読み込みは失敗する。

### `"type": "http"`（リモート）

Streamable HTTP で届くサーバー。名前は英数字・`_`・`-`（先頭は英数字）。

| フィールド | 型 | 中身 |
| --- | --- | --- |
| `url` | 文字列 | `https://host/path`。ポート・ユーザー・クエリ・フラグメント・エスケープなし、ホストは小文字 |
| `tools` | 文字列の配列 | 呼んでよいツール。ほかの `tools/call` は拒否する |
| `token.fromEnv` | 文字列 | トークンを持つ環境変数。書かないか、その変数が空か未設定ならキーチェーンの `mcp <name> <url のホスト>`（`clam login mcp <name>` が置く）、それもなければ聞く |
| `token.header` | 文字列 | トークンを入れるヘッダー。なければ `Authorization: Bearer` |
| `oauth` | オブジェクト | OAuth で認可する。`token` とはどちらか一方 |
| `oauth.clientId` | 文字列 | クライアント登録を受け付けないサーバー向けの、利用者が登録したクライアント |
| `oauth.clientSecret.fromEnv` | 文字列 | `clientSecret` を書くなら必須。`clientId` の secret を持つ環境変数。その変数が空か未設定ならキーチェーンの `mcp-client <name> <url のホスト>`（`clam login mcp <name>` が置く）、それもなければ聞く。`clientId` が必要 |
| `oauth.scope` | 文字列 | 求めるスコープ |
| `oauth.callbackPort` | 整数 | ブラウザが戻ってくる 127.0.0.1 のポート。既定は 33418 |

URL のパスだけを許す `mcp` の rule が 1 つでき、トークンがあれば `mcp-<name>` という資格情報が足される。トークンを取らないサーバーは `token` も `oauth` も書かない。

### `"type": "stdio"`

エージェント VM の中で、独自の送り主 `mcp-<name>` として動くサーバー。名前は小文字・数字・`-`（先頭は小文字か数字、28 文字まで）。

| フィールド | 型 | 既定 | 中身 |
| --- | --- | --- | --- |
| `command` | 文字列 | なし（必須） | イメージの中のプログラム |
| `args` | 文字列の配列 | なし | 引数 |
| `env` | 文字列→文字列 | `PATH` は標準のもの、`HOME` は `/tmp` | 環境変数 |
| `rules` | [rule](#rule) の配列 | なし | このサーバーが送ってよいリクエスト。エージェントの rule とは別 |
| `credentials` | [credential](#credential) の配列 | なし | このサーバーのリクエストにだけ足す資格情報 |
| `pidsMax` | 整数 | 256 | プロセス数の上限（全プロセス合計） |
| `memoryMiB` | 整数 | 1024 | メモリの上限（全プロセス合計） |

エージェントのハーネスには、コマンドが `/clam/agent-init --mcp <name>` の stdio サーバーとして教える。リポジトリの `.mcp.json` にある MCP サーバーは対象外で、エージェントとして動く。

## claude

`clam claude` だけが読む。モデルへの届き方（`provider`）、チームの設定、この Mac の `~/.claude` から写すものを決める。

```json
{
  "claude": {
    "provider": {
      "type": "gateway",
      "baseUrl": "https://llm.corp.example.com/anthropic",
      "token": {"from": "keychain"}
    },
    "managedSettings": "claude/managed-settings.json",
    "managedClaudeMd": "claude/CLAUDE.md",
    "copyUserConfig": true
  }
}
```

| フィールド | 型 | 既定 | 中身 |
| --- | --- | --- | --- |
| `provider` | [provider](#claudeprovider) | `{"type": "anthropic"}` | Claude Code がモデルに届く先と、その資格情報 |
| `managedSettings` | 文字列 | なし | チームの `managed-settings.json` のパス。相対なら `clam.json` のフォルダから。1 MiB まで |
| `managedClaudeMd` | 文字列 | なし | チームの `CLAUDE.md` のパス。読み方は `managedSettings` と同じ |
| `copyUserConfig` | 真偽 | `true` | 始めるたびに、この Mac の `~/.claude`（`CLAUDE_CONFIG_DIR` があればそこ）の一部をエージェントの `~/.claude` に写す。`false` なら写さず、前に写したものはそのまま残る |

### claude.provider

`type` で種類が決まり、その種類のフィールドしか書けない。

| `type` | 届く先 | フィールド |
| --- | --- | --- |
| `anthropic` | Claude API（`api.anthropic.com`）。鍵は `key` の出どころから。`key` がなければ [Agents](agents.md#claude-code) の順で探す | `key` |
| `gateway` | 会社の API ゲートウェイ。Messages API を話すもの | `baseUrl`、`header`、`token` |

`anthropic` の `key` は鍵の出どころ。書くと、ほかの出どころは見ない。`-key-helper` だけはその 1 回のために先に来る。`ttlMs` の 1 秒未満は 1 秒になる。gateway の `token` と違い、apiKeyHelper は `{"from": "command"}` ではなく `{"from": "apiKeyHelper"}` で書く。

| `key` の形 | 出どころ |
| --- | --- |
| `{"from": "apiKeyHelper", "ttlMs": 300000}` | managed settings と `~/.claude/settings.json` の Claude Code の `apiKeyHelper`。この Mac で動かす。プロジェクトの設定は読まない。`ttlMs` ごとに動かし直す。`ttlMs` がなければ設定の `env.CLAUDE_CODE_API_KEY_HELPER_TTL_MS`、その次に clam の環境の同じ変数、どれもなければ 5 分。1 日まで |
| `{"from": "command", "command": "...", "ttlMs": 300000}` | この Mac で動かすコマンドが出力するもの。`ttlMs`（既定 5 分、1 日まで）ごとに動かし直す。`command` は必須 |
| `{"from": "keychain"}` | キーチェーンの API キー、なければプランのトークン（`clam login provider claude` で置く）。どちらもなければ API キーを聞く。環境変数は見ない |
| `{"from": "env"}` | clam 自身の環境変数 `ANTHROPIC_API_KEY`、なければ `CLAUDE_CODE_OAUTH_TOKEN`。どちらもなければ始める前に失敗する |

```json
{"claude": {"provider": {"type": "anthropic", "key": {"from": "apiKeyHelper", "ttlMs": 900000}}}}
```

`gateway` のフィールド:

| フィールド | 型 | 中身 |
| --- | --- | --- |
| `baseUrl` | 文字列 | `https://host/path`。ポート・ユーザー・クエリ・フラグメント・エスケープなし、ホストは小文字。`api.anthropic.com` は書けない（`anthropic` を使う） |
| `header` | 文字列 | トークンを入れるヘッダー。なければ `Authorization: Bearer`。`Host` や `Content-Length` のような、HTTP が自分で決めるヘッダーは書けない |
| `token` | 下の表 | トークンの出どころ。必須 |

| `token` の形 | 出どころ |
| --- | --- |
| `{"fromEnv": "VAR"}` | clam 自身の環境変数 `VAR`。空や未設定なら始める前に失敗する |
| `{"from": "keychain"}` | キーチェーン（`clam login provider claude` で置く）。なければ聞く |
| `{"from": "command", "command": "...", "ttlMs": 300000}` | この Mac で動かすコマンドが出力するもの。`ttlMs`（既定 5 分、1 日まで）ごとに動かし直す。`command` がなければ Claude Code の `apiKeyHelper` |

ゲートウェイには、`baseUrl` の下の `/v1/messages`（`messagesApi` の rule。`count_tokens` もここに入る）への POST と、`/api/hello` への HEAD だけを許す。トークンはゲートウェイ VM にだけ渡り、Claude Code には代わりの値が見える。`gateway` では `-key-helper` は使えない。

### managedSettings と managedClaudeMd

エージェント VM の `/etc/claude-code` に置く。フォルダごと読むだけでマウントされ、エージェントはその中を書き換えることも、フォルダを別のものに置き換えることもできない。Claude Code はここの設定をどの設定より優先する。

- `managed-settings.json` の `env` には、clam が Claude Code に決める変数（`ANTHROPIC_BASE_URL` など）を clam が上書きして入れる。上書きしたものは標準エラーに出る
- 資格情報を取るコマンドの設定（`apiKeyHelper`、`awsAuthRefresh`、`awsCredentialExport`、`customHeadersHelper`、`gcpAuthRefresh`、`otelHeadersHelper`）、`env` の資格情報（下の `copyUserConfig` で抜くもの）、`permissions.disableBypassPermissionsMode` は書けない。Claude Code は VM の中で `--dangerously-skip-permissions` で動く

### copyUserConfig

写すのは `settings.json`、`CLAUDE.md`、`rules`、`commands`、`agents`、`skills`、`output-styles`、`keybindings.json`。リンクはたどり、普通のファイルとフォルダ以外は飛ばす。合わせて 10000 ファイル・64 MiB まで。

`settings.json` からは、この Mac でしか意味がないもの（`hooks`、`statusLine`、`fileSuggestion`、`enabledPlugins`、`extraKnownMarketplaces`、`forceLoginMethod`、`forceLoginOrgUUID`、資格情報を取るコマンド）、`permissions.disableBypassPermissionsMode`、`env` の資格情報（`ANTHROPIC_API_KEY`、`ANTHROPIC_AUTH_TOKEN`、`CLAUDE_CODE_OAUTH_TOKEN`、`ANTHROPIC_CUSTOM_HEADERS`、`ANTHROPIC_FOUNDRY_API_KEY`、`AWS_BEARER_TOKEN_BEDROCK`、`AWS_ACCESS_KEY_ID`、`AWS_SECRET_ACCESS_KEY`、`AWS_SESSION_TOKEN`、`GOOGLE_APPLICATION_CREDENTIALS`）、clam が決める変数を抜く。`HOME` も `CLAUDE_CONFIG_DIR` も絶対パスでなければ写さず、標準エラーにそう出す。

## 拒否されるもの

ファイルを読む時に拒否され、エラーの頭にファイルのパスが付くもの:

- 知らないフィールド、2 つ目の JSON 値
- 1 つのオブジェクトに同じキーが 2 つある。フィールドは大文字小文字（Unicode の畳み込み）だけ違うものも同じキーと見る。Go は最後の 1 つだけを読むため。`env` と `mcpServers` の中の名前は書いたとおりに区別する
- `image` がない（`clam run` の時）
- `rules` に `sender` を書いた
- `presets` に知らない名前がある。`{repo}` を使う preset で `-repo` がないか、`github.com` の GitHub のものでない
- `repo` の `kind` が `github` と `gitlab` 以外、`github.com` と `gitlab.com` 以外の `host` で `kind` がない、`host` が小文字のホスト名でない、`token` が上の 3 つの形のどれでもない。`-repo` がなくても確かめる
- `repo.credential`。トークンは `repo.token` で指す
- `privateHosts` に小文字のホスト名でないもの（大文字、ポート、`*`、IP アドレス、空）がある
- 資格情報の `holdSeconds`。401 で待たせる秒数は、clam が値を更新する資格情報にだけ clam が付ける
- `fromEnv` の変数が未設定か空、値が HTTP ヘッダーに入らない
- 資格情報の名前が、エージェントと stdio の MCP サーバーを通して 2 回ある
- `fromEnv` のない資格情報の名前に空白がある、名前かホストにキーチェーンが持てない文字（英数字、空白、`. _ / -` 以外）がある
- リモートの MCP サーバーの `url` が `https://host/path` の形でない（ポート、ユーザー、クエリ、フラグメント、エスケープ、大文字のホスト）。`token.fromEnv` がなく、`url` のホストがキーチェーンの名前にならない（IPv6 アドレス、英数字以外のホスト）
- MCP サーバーの名前・`type`・`token` と `oauth` の形が合わない、`env` の名前が空か `=` や NUL を含む
- `tools` に知らない名前があるか、同じ名前が 2 回ある
- `tools` に `gcloud` があって `gcloud.apis` が空、`gcloud.apis` があって `tools` に `gcloud` がない、API の名前が `<name>.googleapis.com` の `<name>` の形でない、2 回ある、答えが資格情報や秘密になる API（`iam`、`iamcredentials`、`oauth2`、`secretmanager`、`sts`）
- `claude.provider` の `type` が `anthropic` と `gateway` 以外、`gateway` の `baseUrl` が上の形でないか `api.anthropic.com`、`header` がヘッダー名でない、`token` が上の 3 つの形のどれでもない（`command` や `ttlMs` を `from: command` 以外に書いた、`ttlMs` が 0 から 1 日の外）、`anthropic` の `key` が上の 4 つの形のどれでもない（`from` がない、`from: command` に `command` がない、`command` を `from: command` 以外に、`ttlMs` を `from: apiKeyHelper` と `from: command` 以外に書いた、`ttlMs` が 0 から 1 日の外）
- `claude.managedSettings` や `claude.managedClaudeMd` が空文字
- `gcloud` で、この Mac の gcloud が無い、アカウントにログインしていない、プロジェクトが設定されていない、`gcloud auth print-access-token` が失敗する（ログインのやり直しが要る時など）

`clam login`、`clam logout`、`clam approve` がファイルを読む時は、資格情報の値を探さない。見るのは、知らないフィールド、2 つ目の JSON 値、同じキー、MCP サーバー（`url` を含む）・`tools`・`privateHosts`・`repo` の形、`presets` の名前、資格情報の名前。preset は展開しないので、`-repo` を使う preset があってもよい。

サンドボックスを始める時に拒否されるもの。ほかの rule が足された後に確かめるので、エラーの `rule <n>` は `-repo` の rule、ハーネスの rule、MCP サーバーの rule を前に数えた番号で、`clam.json` の中の位置とは一致しないことがある。`clam login` はファイルを読むだけなので、これらは見ない:

- rule と credential の各表の形に合わない値（大文字のホスト、小文字のメソッド、`/` で始まらないパス、種類の合わないフィールドなど）
- 1 つの資格情報を 2 つの送り主の rule が使う
- 資格情報の値が、エージェントや MCP サーバーのコマンド・環境変数に含まれている
- `claude.managedSettings` が JSON のオブジェクトでない、資格情報を取るコマンドの設定、`env` の資格情報か `permissions.disableBypassPermissionsMode` がある、ファイルが無い、普通のファイルでない、1 MiB を超える（`clam claude` の時）
- `clam claude` で、`env` に clam が Claude Code に決める変数か鍵の代わりの値の変数がある
- `~/.claude` から写すものが 10000 ファイルか 64 MiB を超える、リンクが輪になっている、`settings.json` が JSON のオブジェクトでない（`clam claude` の時）
- `tools` があり、イメージの `clam.tools` ラベルがその tool を名指ししていない（このマシンに無いイメージは先に取ってきてから読む）。VM を始める前に止まる
