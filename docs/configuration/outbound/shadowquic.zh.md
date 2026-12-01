# ShadowQUIC

需要使用带有 `with_quic` 构建标签的 sing-box。

```json
{
  "type": "shadowquic",
  "tag": "shadowquic-out",
  "server": "192.0.2.1",
  "server_port": 1443,
  "username": "alice",
  "password": "replace-with-a-random-secret",
  "server_name": "www.example.com"
}
```

- `server` 和 `server_port`：ShadowQUIC 服务端的地址和 UDP 端口。
- `username` 和 `password`：使用服务端配置的凭证。即使服务端没有受公开信任的证书，JLS 也会验证服务端身份。
- `server_name`：握手时使用的服务器名称，默认取 `server`。若服务端要求不同的 SNI，请显式设置。
- `alpn`：默认使用 `h3`。
- `congestion_control`：拥塞控制算法，可选 `bbr`（默认）、`cubic` 或 `new_reno`。
- `udp_over_stream`：开启后使用 QUIC 流中继 UDP，而不是原生 QUIC 数据报。默认关闭。
- `network`：将出站限制为 `tcp` 或 `udp`。默认两者均启用。

其他连接选项参阅[拨号字段](/zh/configuration/shared/dial/)。
