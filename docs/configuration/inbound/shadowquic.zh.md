# ShadowQUIC

需要使用带有 `with_quic` 构建标签的 sing-box。入站监听 UDP 端口，可中继 TCP 和 UDP 流量。协议使用 JLS 进行认证，无需在配置中提供证书。

```json
{
  "type": "shadowquic",
  "tag": "shadowquic-in",
  "listen": "::",
  "listen_port": 1443,
  "users": [
    { "username": "alice", "password": "replace-with-a-random-secret" }
  ],
  "jls_upstream": {
    "server": "www.example.com",
    "server_port": 443
  }
}
```

- `users`：用户名必须唯一且非空，密码也不能为空。认证后的用户名可用于匹配[路由规则 `auth_user`](/zh/configuration/route/rule/#auth_user)。用户列表为空时，不接受任何代理用户。
- `jls_upstream`：必填。未通过认证的流量会转发到此 QUIC 服务器。请设置 `server` 和 `server_port`，确保上游支持基于 UDP 的 QUIC。可按需设置[拨号字段](/zh/configuration/shared/dial/)；`rate_limit` 限制转发速率，单位为比特/秒，`0` 表示不限速。
- `server_name`：服务端期望客户端发送的 SNI，默认使用 `jls_upstream.server` 中的主机名。若上游地址是 IP，且未显式设置此字段，则不检查 SNI。
- `alpn`：默认使用 `h3`。客户端与服务端必须至少有一个相同的 ALPN 值。

套接字设置参阅[监听字段](/zh/configuration/shared/listen/)。服务端支持通过原生 QUIC 数据报或 QUIC 流中继 UDP。不支持 0-RTT 早期数据、SunnyQUIC 或通过 ShadowQUIC 协议本身管理用户。

在 superpower 版本中，节点可通过托管用户 API 新增用户、更新密码、删除用户或替换整个用户列表，无需重启入站。`username` 是稳定的用户 ID。更新仅影响后续认证，不会断开已认证的会话。
