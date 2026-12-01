# ShadowQUIC

Requires a build with `with_quic`. The inbound listens on UDP and relays TCP and UDP traffic. It uses JLS authentication and does not require a certificate in the configuration.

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

- `users`: Unique, nonempty usernames with nonempty passwords. The authenticated username is used by the [route `auth_user` rule](/configuration/route/rule/#auth_user). An empty list accepts no proxy users.
- `jls_upstream`: Required QUIC server for traffic that does not authenticate. Set `server` and `server_port`, plus [dial fields](/configuration/shared/dial/) if needed. Choose an upstream that serves QUIC over UDP. Optional `rate_limit` limits forwarding in bits per second; zero is unlimited.
- `server_name`: Expected client SNI; defaults to the hostname in `jls_upstream.server`. If the upstream is an IP address and no name is set, no SNI check is performed.
- `alpn`: Defaults to `h3`. The client and server must share at least one value.

See [listen fields](/configuration/shared/listen/) for socket options. The server accepts both native QUIC datagrams and UDP over QUIC streams. Early data (0-RTT), SunnyQUIC and in-band user administration are not supported.

In the superpower build, the node's managed-user API can add, rotate, delete or replace users without restarting the inbound. The `username` is the stable user ID. Updates apply to new authentication and do not disconnect already authenticated sessions.
