# EasyTier

`easytier` 端点以节点身份加入 [EasyTier](https://github.com/EasyTier/EasyTier) 网络。

EasyTier 内核以 WebAssembly 形式内嵌并运行在 sing-box 中，不需要外部 `easytier-core` 进程。

!!! quote ""

    默认安装不包含 EasyTier，参阅 [安装](/zh/installation/build-from-source/#构建标记)。

## 结构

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

  ... // UDP NAT 字段

  ... // 拨号字段
}
```

!!! note ""

    当内容只有一项时，可以忽略 JSON 数组 [] 标签

## 字段

### network_name

==必填==

EasyTier 网络名称。

### network_secret

EasyTier 网络密钥。

### hostname

向其他节点通告的主机名。

默认使用系统主机名。

### address

==必填==

本节点的虚拟地址：一个 IPv4 前缀，以及可选的一个 IPv6 前缀，例如 `10.144.0.10/24` 和 `fd00:144::10/64`。

地址为静态配置，不支持 DHCP。只有双方都配置了 IPv6 地址时，节点之间才能通过 IPv6 互访。

### peers

要连接的节点 URL，例如 `tcp://198.51.100.1:11010` 或 `udp://peer.example.com:11010`。

仅支持 `tcp://` 和 `udp://`。内嵌的 EasyTier 内核不包含 `ws`、`wss`、`quic` 和 `wg` 传输；只使用这些传输的节点，仍可经同时接受 `tcp` 或 `udp` 的节点中继访问。

域名通过 sing-box DNS 路由解析，参阅 [拨号字段](/zh/configuration/shared/dial/) 中的 `domain_resolver`。

`peers` 与 `listeners` 至少需要设置一项。

### listeners

接受其他节点连接的监听 URL，例如 `tcp://0.0.0.0:11010`。仅支持 `tcp://` 和 `udp://`。

默认不开启监听。

监听 socket 不使用拨号字段。

### stun_servers

用于 IPv4 NAT 穿透的 UDP STUN 服务器。

默认使用 EasyTier 内核内置的公共服务器。

### stun_servers_v6

用于 IPv6 NAT 穿透的 UDP STUN 服务器。

默认使用 EasyTier 内核内置的公共服务器。

### tcp_stun_servers

用于 NAT 穿透的 TCP STUN 服务器。

默认使用 EasyTier 内核内置的公共服务器。

### disable_stun

不使用任何 STUN 服务器，包括 EasyTier 内核内置的公共服务器。

与 `stun_servers`、`stun_servers_v6` 和 `tcp_stun_servers` 冲突。

### disable_p2p

不与节点直连，所有流量经配置的节点中继。

### disable_encryption

禁用节点间加密。

网络内所有节点必须一致。

### encryption_algorithm

节点间加密算法，例如 `aes-gcm`。

默认使用 EasyTier 内核的默认算法。网络内所有节点必须一致。

### system

使用系统接口。

需要特权且不能与已有系统接口冲突。

启用时，其他节点发往本节点地址的流量由操作系统接收。

如果禁用，sing-box 使用内部网络栈，其他节点发往本节点地址的连接以回环地址为目标，由 sing-box 路由。

### name

系统接口的自定义接口名。

默认使用自动生成的 `easytier` 接口名。

### mtu

隧道 MTU。

默认使用 `1380`。

### udp_timeout

UDP NAT 过期时间。

默认使用 `5m`。

## UDP NAT 字段

参阅 [UDP NAT 字段](/zh/configuration/shared/udp-nat/)。

## 拨号字段

拨号字段作用于本节点与其他节点之间的连接。

NAT 穿透需要绑定本地 socket，因此设置 `detour` 时不可用。

参阅 [拨号字段](/zh/configuration/shared/dial/)。

## 说明

本端点支持从 TUN 入站对 TCP、UDP 和 ICMP 连接进行 L3 转发，参阅 [预匹配](/zh/configuration/shared/pre-match/)。

不支持 DHCP、子网代理、出口节点、端口转发、Magic DNS 和 EasyTier Web 配置服务器。
