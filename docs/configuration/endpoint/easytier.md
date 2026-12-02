# EasyTier

`easytier` endpoint joins an [EasyTier](https://github.com/EasyTier/EasyTier) network as a peer.

The EasyTier core is embedded as WebAssembly and runs inside sing-box, so no external `easytier-core` process is required.

!!! quote ""

    EasyTier is not included by default, see [Installation](/installation/build-from-source/#build-tags).

## Structure

```json
{
  "type": "easytier",
  "tag": "easytier-ep",

  "network_name": "",
  "network_secret": "",
  "hostname": "",
  "address": [],
  "peers": [],
  "listeners": [],
  "stun_servers": [],
  "stun_servers_v6": [],
  "tcp_stun_servers": [],
  "disable_stun": false,
  "disable_p2p": false,
  "disable_encryption": false,
  "encryption_algorithm": "",
  "system": false,
  "name": "",
  "mtu": 1380,
  "udp_timeout": "5m",

  ... // UDP NAT Fields

  ... // Dial Fields
}
```

!!! note ""

    You can ignore the JSON Array [] tag when the content is only one item.

## Fields

### network_name

==Required==

EasyTier network name.

### network_secret

EasyTier network secret.

### hostname

Hostname advertised to other peers.

The system hostname is used by default.

### address

==Required==

Virtual addresses of this node: one IPv4 prefix, and optionally one IPv6 prefix, for example `10.144.0.10/24` and `fd00:144::10/64`.

Addresses are static, DHCP is not supported. Peers can only reach each other over IPv6 when both have an IPv6 address.

### peers

Peer URLs to connect to, for example `tcp://198.51.100.1:11010` or `udp://peer.example.com:11010`.

Only `tcp://` and `udp://` are supported. The embedded EasyTier core does not include the `ws`, `wss`, `quic` and `wg` transports; peers that only use them can still be reached through a relay peer that also accepts `tcp` or `udp`.

Domain names are resolved through the sing-box DNS router, see `domain_resolver` in [Dial Fields](/configuration/shared/dial/).

At least one of `peers` and `listeners` is required.

### listeners

Listener URLs accepting other peers, for example `tcp://0.0.0.0:11010`. Only `tcp://` and `udp://` are supported.

No listener is opened by default.

Listener sockets do not use the dial fields.

### stun_servers

UDP STUN servers used for NAT traversal over IPv4.

The public servers of the EasyTier core are used by default.

### stun_servers_v6

UDP STUN servers used for NAT traversal over IPv6.

The public servers of the EasyTier core are used by default.

### tcp_stun_servers

TCP STUN servers used for NAT traversal.

The public servers of the EasyTier core are used by default.

### disable_stun

Do not use any STUN server, including the public servers of the EasyTier core.

Conflicts with `stun_servers`, `stun_servers_v6` and `tcp_stun_servers`.

### disable_p2p

Do not connect to peers directly, relay all traffic through the configured peers.

### disable_encryption

Disable encryption between peers.

Must be consistent across the network.

### encryption_algorithm

Encryption algorithm between peers, for example `aes-gcm`.

The default algorithm of the EasyTier core is used by default. Must be consistent across the network.

### system

Use a system interface.

Requires privilege and cannot conflict with existing system interfaces.

When enabled, the operating system receives traffic from peers to the addresses of this node.

If disabled, sing-box uses an internal network stack, and connections from peers to the addresses of this node are routed by sing-box with a loopback destination.

### name

Custom interface name for the system interface.

An automatically generated `easytier` interface name is used by default.

### mtu

Tunnel MTU.

`1380` will be used by default.

### udp_timeout

UDP NAT expiration time.

`5m` will be used by default.

## UDP NAT Fields

See [UDP NAT Fields](/configuration/shared/udp-nat/) for details.

## Dial Fields

Dial fields apply to connections to other peers.

NAT traversal binds local sockets, so it is not available with `detour`.

See [Dial Fields](/configuration/shared/dial/) for details.

## Notes

The endpoint supports L3 forwarding of TCP, UDP and ICMP connections from a TUN inbound, see [Pre-match](/configuration/shared/pre-match/).

DHCP, subnet proxy, exit nodes, port forwarding, Magic DNS and the EasyTier Web configuration server are not supported.
