# ShadowQUIC

Requires a build with `with_quic`.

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

- `server` and `server_port`: ShadowQUIC server address and UDP port.
- `username` and `password`: Credentials configured on the server. JLS authenticates the server even if it does not have a publicly trusted certificate.
- `server_name`: Server name sent in the handshake. Defaults to `server`; set it explicitly when the server expects a different SNI.
- `alpn`: Defaults to `h3`.
- `congestion_control`: `bbr` (default), `cubic` or `new_reno`.
- `udp_over_stream`: Use QUIC streams for UDP instead of native QUIC datagrams. Disabled by default.
- `network`: Restrict the outbound to `tcp` or `udp`. Both are enabled by default.

See [dial fields](/configuration/shared/dial/) for connection options.
