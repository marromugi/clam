# 各自の設定（~/.clam）

`clam.json` はリポジトリに置いてチームで持つ。各自の値（VM のメモリ、使う gcloud のアカウントなど）は各自の `~/.clam/config.json` に書き、clam はそれを `clam.json` に重ねて読む。clam が各自のために書く記録も `~/.clam/` に置く。秘密の値はどちらにも書かず、これまでどおり macOS のキーチェーンに置く。読み手は `cmd/clam/userconfig.go` と `host/userdir`。

## 置き場所

| パス | 書く人 | 中身 |
| --- | --- | --- |
| `~/.clam/config.json` | その人自身 | `clam.json` と同じ形の設定。`clam schema` の JSON Schema がそのまま使える |
| `~/.clam/approved/` | `clam approve` と、始めるときの確かめ | 各自が最後に承認した `clam.json` の中身（[team-config.md](team-config.md#置き場所)） |
| `~/.clam/audit/` | ゲートウェイの記録 | サンドボックスごとの監査の記録（[audit-log.md](audit-log.md)） |

`~/.clam` は `os.UserHomeDir()` の下で、フォルダは 0700 で作る。

### 前の置き場所からの移し

`approved/` と `audit/` は前は `os.UserConfigDir()/clam/`（`~/Library/Application Support/clam/`）にあった。それぞれ最初に使うときに一度だけ移す。

- `~/.clam/<名前>` がなく、前の場所にあれば、フォルダごと `rename` で移す。移ったあと、前の `clam/` が空なら消す。
- `~/.clam/<名前>` がもうあれば何もしない。前の場所に残ったものはそのまま残し、読まない。
- `rename` は一度に移るか、何も移らないかのどちらか。失敗したら、二つのパスと理由を言ってコマンドは失敗し、手で移すように言う。何も移っていないので、直してからもう一度動かせばよい。同時に動いたもう一つの clam が先に移した時は、それを使う。

## 重ね方

ベースは選んだ `clam.json`（[config.md](config.md#どの-clamjson-を読むか)：`-config`、`-dir`、`-repo`、`./clam.json`）。その上に `~/.clam/config.json` を重ねる。`~/.clam/config.json` がなければ `clam.json` だけ、`clam.json` がなければ `~/.clam/config.json` だけが設定になる。`-config ''` は `clam.json` を読まないだけで、`~/.clam/config.json` は読む。

重ね方はフィールドの種類で決まる。

- **一つの値**：各自の値で置き換える。
- **名前つきの組**：名前ごとに合わせ、同じ名前のものは各自のもので丸ごと置き換え、ほかは足す。
- **リスト**：`clam.json` のものの後に各自のものを足す。同じものが二つになると `clam.json` に二度書いたのと同じに読む（`tools` なら失敗、`rules` ならそのまま）。
- **入れ物**：中のフィールドごとに、それぞれの決まりで重ねる。

どのフィールドも各自が置き換えられる。

| フィールド | 決まり |
| --- | --- |
| `$schema` | 一つの値（clam は読まない） |
| `image` | 一つの値 |
| `pidsMax` | 一つの値 |
| `memoryMiB` | 一つの値 |
| `env` | 名前つきの組（変数名で） |
| `rules` | リスト |
| `presets` | リスト |
| `credentials` | 名前つきの組（`name` で）。置き換えたものは元の位置、新しいものは後ろ。各自のファイルの中で同じ `name` が二つあれば失敗 |
| `repo` | 入れ物 |
| `repo.host` | 一つの値 |
| `repo.kind` | 一つの値 |
| `repo.token` | 一つの値（`fromEnv` と `from` のどちらか一方なので、丸ごと） |
| `privateHosts` | リスト |
| `allow` | 入れ物 |
| `allow.urls` | リスト |
| `allow.hosts` | リスト |
| `mcpServers` | 名前つきの組（サーバー名で）。中の `rules`・`credentials` もサーバーごと置き換わる |
| `tools` | リスト |
| `gcloud` | 入れ物 |
| `gcloud.apis` | リスト |
| `claude` | 入れ物 |
| `claude.provider` | 一つの値（`type` で形が決まるので、丸ごと） |
| `claude.managedSettings` | 一つの値。相対パスは、その値を書いたファイルのフォルダから |
| `claude.managedClaudeMd` | 一つの値。相対パスは、その値を書いたファイルのフォルダから |
| `claude.copyUserConfig` | 一つの値 |

値に `null` を書くと、一つの値では置き換えになり、clam の既定値に戻る。名前つきの組の要素の `null` は、その要素を `null` で置き換える（`env` なら空の値、`mcpServers` なら読めずに失敗）。名前つきの組・リスト・入れ物そのものの `null` は何も足さない。

`-repo` のとき、どの `clam.json` を読むかは `clam.json` 自身の `repo` で決める。重ねた後の `repo` は、clone と push に使う。

## 承認

承認は `clam.json` にだけ要る。`~/.clam/config.json` はどのサンドボックスの外にもあり、その人自身が書くので承認しない。承認の中身と差分は `clam.json` だけのもので、重ねた結果ではない。

エージェント VM に入るのは、二つのボリューム（ワークスペースの写しとホーム）だけで、ホストのフォルダはマウントしない（`host/sandbox/sandbox.go` の `startVM`）。`~/.clam` が写しに入るのは、clam を動かすフォルダが `~/.clam` を含むとき（`~` で動かしたときなど）だけで、そのときも写しなので、エージェントがホストの `~/.clam` を書き換えることはない。

## 読み方とエラー

1. `~/.clam/config.json` だけを `clam.json` と同じ形として読む。知らないフィールド、同じキーが二つ、`type` のない MCP サーバーなどはここで失敗し、エラーは `~/.clam/config.json` のパスで始まる。
2. 上の決まりで重ねる。
3. 重ねたものを `clam.json` と同じに読む。ここでのエラー（`gcloud.apis` があるのに `tools` に `gcloud` がない、など、二つのファイルにまたがりうるもの）は `<clam.json のパス> + <~/.clam/config.json のパス>:` で始まる。`clam.json` がなければ `~/.clam/config.json` のパスだけ。

## どの層から来たか

重ねるときに、各自のファイルから来た値を記録する。`configFile.origin(field)` が、`field` の値がどこから来たかを返す。

- `fromUser`：`~/.clam/config.json`
- `fromRepo`：`clam.json`
- `fromDefault`：どちらにも書いてない、または各自のファイルの `null` で既定値に戻した（clam の既定値）

`field` は `clam.json` に書く名前をドットでつないだもの。

- 一つの値と入れ物：`memoryMiB`、`repo.host`、`claude.provider`
- 名前つきの組の要素：`env.LANG`、`mcpServers.docs`、`credentials.github-api`
- リストの要素：重ねた後の位置で `rules.3`、`allow.hosts.0`

名前つきの組とリストそのもの（`env`、`rules` など）は、各自のファイルに書いてあれば（空でも）`fromUser`。入れ物（`repo`、`claude` など）は、中のどれかが各自のファイルから来ていれば `fromUser`。名前つきの組の要素は、その名前のとおりのパスでだけ答える（`env` の `A.B` は `env.A.B`、`env.A` ではない）。始めるときの表示は、これで各自の値に印をつける。
