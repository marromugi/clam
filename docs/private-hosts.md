# 私的アドレスにあるホスト

ゲートウェイは、普段は公開アドレスにしかつながない。Mac から VPN や社内の LAN でしか届かないホスト（社内の GitLab、社内の LLM ゲートウェイなど）は、clam.json の `privateHosts` に書いたときだけ届く。

```json
{"privateHosts": ["gitlab.corp.example", "llm.corp.example"]}
```

## 決まり

- 書いたホストへの接続に限り、ゲートウェイの connector はそのホスト名が引けた私的アドレスにもつなぐ。どの rule、grant、`repo` に当たったリクエストでも同じ。
- 私的アドレスとは 10.0.0.0/8、172.16.0.0/12、192.168.0.0/16、fc00::/7（`gateway.Private`）。
- 書いたホストでも、ループバック、リンクローカル（169.254.0.0/16、クラウドのメタデータのアドレスを含む）、マルチキャスト、未指定のアドレス、100.64.0.0/10 などは拒む。
- IP アドレスを直に名指しした接続には許さない。書けるのはホスト名だけ（小文字で、ドットを含み、末尾のドット・ポート・ワイルドカードなし）。
- 何も自動では足さない。`repo.host` も、今後の `claude.provider` のホストも、私的アドレスにあるなら自分で書く。
- 書いていないホストが私的アドレスに引けたら、connector は拒み、`add "<host>" to privateHosts in clam.json` と答える。エージェントにはそれが 502 の本文として届く。
- 書くだけでは何も届かない。そのホストへのリクエストを通す rule、`repo`、grant は別に要る。

## どこを通るか

| 場所 | 何をするか |
| --- | --- |
| `clam.json` の `privateHosts` | ユーザーが書く。読むときに形を確かめる（`policy.CheckPrivateHosts`） |
| `sandbox.Spec.PrivateHosts` → `policy.Gateway.PrivateHosts` | ホストがゲートウェイ VM に渡す policy に入る。rule やエージェントは広げられない |
| connector（`gateway-init --connector <hosts>`） | 上の決まりでつなぐ |
| egress | 起動時の rule の記録（`audit.Rules.PrivateHosts`）に入れる。記録できなければ何も送らないので、許しが記録より先に効くことはない |
| TLA+ モデル | `PrivateOnlyListed`。書いていない私的ホストには、egress を取られても届かない（`NoPrivateReach`） |
