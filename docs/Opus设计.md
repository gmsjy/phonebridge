# Opus 设计说明

## 1. 结论

PhoneBridge 的实时音频方案采用“WebRTC/UDP 主路径、WSS 兼容回退”：

- 电脑端使用 Pion WebRTC v4.2.30：`TrackLocalStaticSample` 发送 Opus RTP，`OnTrack` 接收浏览器麦克风 RTP。
- 手机端使用浏览器原生 `RTCPeerConnection`、NetEq 和 NACK，不额外下发 WASM，不改变 PWA 的安装方式。
- WSS 保留信令、设备状态、媒体控制和自动回退；回退路径继续支持裸 Opus（WebCodecs）与 PCM，原有 `0x01`/`0x02` 消息保持兼容。
- 默认 `--codec auto` 优先建立 WebRTC；初始化失败、ICE 失败、连接断开超过 3 秒或发送失败时自动切回 WSS。
- `--codec pcm` 同时关闭 WebRTC 和 Opus，固定使用 PCM over WSS。
- 降噪仍然统一在电脑端执行；WebRTC 与 WSS Opus 模式都是先解码为 PCM 再降噪。

当前目标是同一局域网内的低延迟实时音频。跨公网 NAT 所需的 STUN/TURN、多设备并发和企业级鉴权不在当前范围内。

## 2. 设计目标与边界

### 2.1 目标

1. 在同一局域网内把音频放到 UDP，避免 WebSocket/TCP 的队头阻塞。
2. 使用 Opus RTP 降低带宽，电脑到手机目标 96 kbps，手机到电脑约束最大 48 kbps。
3. 使用 NACK/RTX 重传短时丢包，使用 NetEq、40 ms 重排缓冲和最多 3 帧 PLC 处理抖动与缺口。
4. 所有队列有界，拥塞时丢弃旧帧，不让延迟无上限累积。
5. WebRTC 失败时自动回退 WSS PCM/Opus，不中断连接和另一方向。
6. 不引入 CGO 和本地动态库，继续支持 `CGO_ENABLED=0` 构建。
7. 保持旧手机页面和 WSS 二进制协议兼容。

### 2.2 当前边界

- 不配置 STUN/TURN，只收集本机 UDP 候选，面向同一局域网；跨 NAT 或 Wi-Fi 隔离场景可能只能回退 WSS。
- 不宣称 Pion 编码器已开启 Opus in-band FEC。SDP 保留 `useinbandfec=1` 以便协商，但真正验证生效的是 NACK、重传、NetEq、重排和 PLC。
- 不做多路同时连接。同一时间只服务一台手机，避免多路 RTP 会话和资源争抢。
- 不引入 WASM 编解码器。浏览器不具备 WebRTC 能力时才走 WSS 回退，不增加包体和初始化成本。

## 3. 协议设计

### 3.1 二进制消息

| 类型 | 方向 | 布局 | 说明 |
| --- | --- | --- | --- |
| `0x01` | 电脑 → 手机 | `0x01` + PCM | 立体声 48 kHz、16-bit、20 ms，保持原格式 |
| `0x02` | 手机 → 电脑 | `0x02` + PCM | 单声道 48 kHz、16-bit、20 ms，保持原格式 |
| `0x03` | 电脑 → 手机 | `0x03` + `seq:uint32 BE` + raw Opus | 一帧一个 Opus 包 |
| `0x04` | 手机 → 电脑 | `0x04` + `seq:uint32 BE` + raw Opus | 一帧一个 Opus 包 |

WebSocket 本身保留消息边界，所以不需要再写长度字段。Opus 包为裸包，不是 Ogg 容器。序列号使用 32 位大端，便于跨语言实现和抓包阅读。

### 3.2 能力声明与协商

服务端连接后先发送 `config`：

```json
{
  "type": "config",
  "protocolVersion": 2,
  "codecs": ["pcm", "opus"],
  "sampleRate": 48000,
  "channels": 2,
  "frameFrames": 960,
  "micChannels": 1,
  "opus": {
    "frameMS": 20,
    "speakerBitrate": 96000,
    "micBitrate": 48000
  }
}
```

WSS 回退路径的 Opus 协商在收到 `config` 后仍会后台进行，用于保证 WebRTC 随时失败都能立即切回可用编码；WebRTC 连接成功后 WSS 不发送媒体帧。手机先检查服务端是否声明 `opus`，再调用 WebCodecs 的 `isConfigSupported()`。检查通过后发送：

```json
{"type":"negotiate","speaker":"opus","mic":"opus"}
```

服务端按方向确认并返回：

```json
{"type":"negotiated","speaker":"opus","mic":"opus"}
```

服务端不会因为客户端“声称支持”就直接使用 Opus；客户端需要先完成本地配置检查。服务端返回的结果才是最终状态，任一方失败都可以该方向为 `pcm`。

### 3.3 向后兼容

- 旧客户端不认识 `codecs`、`protocolVersion`、`opus` 字段，会忽略它们并继续发送 PCM。
- 未收到 `negotiate` 时，服务端完全按 PCM 处理。
- `--codec pcm` 只声明 `["pcm"]`，并且拒绝接收 `0x04`。
- 新客户端收到 PCM 时仍按 `0x01` / `0x02` 处理，不依赖当前协商状态判断格式；因此切换瞬间已经在途的旧格式帧不会误解析。

## 4. 编解码参数

| 方向 | 采样率 | 通道 | 帧长 | 码率策略 | 说明 |
| --- | --- | --- | --- | --- | --- |
| 电脑 → 手机（WebRTC） | 48 kHz | 2 | 20 ms | 目标 96 kbps，服务端关闭 VBR，复杂度 5 | RTP 每包一帧 Opus，浏览器 NetEq 播放 |
| 手机 → 电脑（WebRTC） | 48 kHz | 1 | 20 ms | 浏览器约束最大 48 kbps | RTP 接收后重排、PLC、解码、降噪 |
| 电脑 → 手机（WSS 回退） | 48 kHz | 2 | 20 ms | 目标 96 kbps，服务端 CBR | `0x01` PCM 或 `0x03` Opus |
| 手机 → 电脑（WSS 回退） | 48 kHz | 1 | 20 ms | 目标 48 kbps，浏览器可 VBR | `0x02` PCM 或 `0x04` Opus |

选择原因：

- 20 ms 与现有 AudioWorklet、WASAPI 采集、RTP 和队列模型一致，避免重新设计分帧。
- 服务端编码复杂度设为 5，在 i5-10400 上单帧约 0.24 ms，远小于 20 ms 帧周期。
- PCM 的 `0x01` / `0x02` 消息没有序列号，不能改变字段含义；序列号只出现在新的 `0x03` / `0x04` 中。
- WebRTC 固定 UDP 端口范围 `50000-50100`；部署时需要放行入站 UDP。

## 5. 电脑声音 → 手机

```text
WASAPI 回环采集
  -> 20 ms 立体声 PCM
  -> WebRTC ready 时：Pion Opus 编码 -> TrackLocalStaticSample -> RTP/DTX/SRTP/UDP
     -> 浏览器 RTCPeerConnection -> NetEq -> Audio 元素与 Web Audio 分析
  -> WebRTC 未就绪时：有界队列（16 帧）-> WSS PCM/Opus -> WebCodecs / AudioWorklet
  -> 手机扬声器
```

WebRTC 就绪后，采集回调直接编码并写入音频轨道，不再经过 WSS 媒体队列；WSS 只保留信令、状态和控制。回退路径中，采集回调进入队列时分配序列号，队列满载丢帧会留下真实序列缺口，供诊断和 PLC 使用。

发送失败或轨道写入失败会触发 WebRTC 会话关闭并通知浏览器回退 WSS。WSS 发送 worker 不阻塞读循环，队列满时丢弃最旧帧，保持延迟上限。

## 6. 手机麦克风 → 电脑

```text
手机麦克风
  -> 浏览器 RTCPeerConnection（Opus）
  -> RTP/UDP（NACK + RTX）
  -> Pion OnTrack
  -> 40 ms / 最多 32 包重排缓冲
  -> 16 位 RTP 序列号缺口统计
  -> Pion/纯 Go Opus 解码 + 最多 3 帧 PLC
  -> MicSink 有界输入队列
  -> 电脑端降噪
  -> WAV / 虚拟声卡
```

浏览器 WebRTC 本身负责 Opus 编码、RTP 时间戳和序列号。WSS 回退路径才由页面维护 32 位序列号。

电脑端规则：

- 正常收到连续包：解码后送入 `MicSink`。
- 短暂乱序：在 40 ms 重排窗口内等待缺包；Windows 定时器粒度下实测通常增加约 20 ms。
- 超时仍缺失 1–3 帧：调用 `DecodePLC` 补齐，再解码当前包。
- 缺口大于 3 帧或与期望序列相差超过 32 包：清空重排缓冲、重置解码状态，避免一次网络停顿生成大量合成音频。
- 空载荷 RTP 包（浏览器静音或 DTX）：只推进序列号，不触发 PLC 或解码错误。
- 序列号重复：直接丢弃；RTP 序列号按 16 位回绕比较，`65535 -> 0` 不视为跳变。
- 解码失败：记录 `rtcErrors` 与 `opusErrors`，不把损坏的 PCM 送入后续链路。

### 6.1 降噪顺序的取舍

降噪仍然在电脑端执行，但 Opus 模式下必须先解码再降噪：

```text
PCM 模式：手机原始 PCM -> 电脑端降噪
Opus 模式：手机编码 -> 网络 -> 电脑解码 -> 电脑端降噪
```

因此 Opus 模式并不是“完全原始输入”。48 kbps 的语音编码可能先改变噪声和语音细节，随后降噪面对的是解码后的 PCM。对降噪质量最敏感时，应使用 `--codec pcm`；对弱 Wi-Fi 带宽和延迟更敏感时，Opus 更有价值。这个取舍被明确保留为命令行策略，而不是暗中替用户决定。

## 7. 失败与恢复策略

### 7.1 手机端

- 页面创建 `RTCPeerConnection({iceServers: []})`，添加 `sendrecv` 音频 transceiver，优先选择 Opus。
- offer 生成后在 Opus rtpmap 后插入 `a=rtcp-fb:<pt> nack`，确保 Chromium/Edge 的音频 offer 实际请求 NACK。
- `connectionstatechange` 为 `failed`/`closed` 立即回退；`disconnected` 保持 3 秒宽限，仍未恢复则回退。
- 回退时关闭 PeerConnection、标记本连接禁用 WebRTC 并通知服务端；麦克风通过 `sender.replaceTrack()` 重新挂接到现有 WSS 音频链，无需二次 SDP 协商。
- WSS 回退路径下，启动协商前仍检查 `AudioEncoder`/`AudioDecoder.isConfigSupported()`；运行时报错、Ogg 容器（`OggS`）或非 20 ms 输出时回退 PCM。
- WebCodecs 输出时间戳可能相对输入舍入 1 微秒，WSS Opus 待发送序列按帧长四分之一以内的最近时间戳匹配，不能使用精确键查找。
- 页面关闭或重连时清空 PeerConnection、待映射时间戳、序列号和编解码器状态。

### 7.2 电脑端

- WebRTC 会话创建失败、offer/answer 失败、ICE 收集超时 3 秒或连接失败时发送 `webrtc-fallback`，页面自动回退 WSS。
- WSS 断开时关闭并清理当前 PeerConnection；新的 offer 会替换旧会话，先关闭旧连接再安装新连接。
- 麦克风 Opus 解码器按会话串行使用；RTP 重排缓冲有独立定时器，关闭时停止定时器并清空缓存。
- `/api/status` 增加 `transport`、`rtcSpeakerFrames`、`rtcMicFrames`、`rtcErrors`，并继续提供 `opusPLCFrames`、`opusSeqGaps`、`opusDuplicates`、`opusErrors`，便于设备状态页诊断。
- WebRTC 发送异常只触发会话回退，不修改 WSS 协议能力和已有连接槽清理逻辑。

## 8. 性能与互通验证

### 8.1 服务端基准

测试环境：Windows amd64，Intel Core i5-10400，`Go 1.24`，`CGO_ENABLED=0`。

| 基准 | 单帧耗时 | 相对 20 ms 周期 | 典型分配 |
| --- | --- | --- | --- |
| 立体声 48 kHz Opus 编码 | 约 0.24 ms | 约 1.2% 单核 | 1 次，256 B |
| 单声道 48 kHz Opus 解码 | 约 0.04 ms | 约 0.2% 单核 | 2 次，约 2.1 KiB |

这证明纯 Go 编解码不是实时链路的主要延迟来源；最大延迟仍来自 Wi-Fi 抖动和手机播放缓冲策略。

### 8.2 浏览器互通

使用无头 Edge 159 实际验证：

1. `AudioEncoder` 和 `AudioDecoder` 的 Opus 配置均返回 `supported: true`。
2. Go 生成的裸 Opus 包可被浏览器解码为 960 帧/20 ms。
3. 浏览器生成的包是裸 Opus（首字节 `0x78`，不是 `OggS`），交给 Go 后每个包均解码为 960 帧。
4. 浏览器 5 个 20 ms 输入的 flush 测试输出 6 个包，包长 93–157 字节；这验证了编码器尾帧和容器格式处理，也说明不能用“输入帧数一定等于未 flush 输出帧数”作假设。

### 8.3 WebRTC/UDP 真实链路实测

测试环境：Windows amd64、真实 WASAPI 输出设备、VB-Audio Virtual Cable 回路、Edge 159、Pion WebRTC，Clumsy/WinDivert 对 UDP `50000-50100` 注入丢包。**不是 Android/iOS 手机真机或 Wi-Fi 射频测试。**

电脑 → 手机（14 个脉冲，每轮约 13 秒）：

| UDP 丢包率 | 到达脉冲 | 输出延迟 P50 / P95 / 最大 (ms) | 浏览器 NACK |
| --- | --- | --- | --- |
| 0% | 14 / 14 | 195.3 / 200.5 / 200.9 | 0 |
| 1% | 14 / 14 | 212.6 / 217.2 / 217.5 | 10 |
| 3% | 14 / 14 | 209.4 / 217.3 / 224.8 | 32 |
| 5% | 14 / 14 | 210.8 / 233.8 / 234.8 | 54 |
| 10% | 13 / 14 | 212.6 / 227.3 / 232.3 | 94 |

手机麦克风 → 电脑（14 个脉冲，每轮约 13 秒）：

| UDP 丢包率 | WAV 到达 | WAV 延迟 P50 / P95 / 最大 (ms) | 重传包 | PLC 帧 | 序列缺口 | 解码错误 |
| --- | --- | --- | --- | --- | --- | --- |
| 0% | 14 / 14 | 126.1 / 131.4 / 132.3 | 0 | 0 | 0 | 0 |
| 1% | 14 / 14 | 137.0 / 146.8 / 149.1 | 14 | 6 | 6 | 0 |
| 3% | 14 / 14 | 133.5 / 149.3 / 167.4 | 40 | 28 | 23 | 0 |
| 5% | 14 / 14 | 140.2 / 160.0 / 160.5 | 47 | 39 | 28 | 0 |
| 10% | 14 / 14 | 126.2 / 169.8 / 175.0 | 101 | 66 | 60 | 0 |

全部 10 轮 `transport` 均为 `webrtc`，自动回退次数为 0，麦克风队列丢帧为 0，Opus 解码错误为 0。10% 丢包下扬声器有 1 个脉冲未恢复，说明 NACK 重传本身也会被注入丢包，不能保证零丢失；但 P95 延迟仍被控制在约 227 ms，而不是旧 WSS/TCP 的 500 ms 缓冲上限附近或秒级停顿。

## 9. 网络条件与后续演进

当前主路径是 WebRTC over UDP：

- **NACK/RTX**：接收端报告缺失 RTP 序列号，发送端重传；本次 10% 丢包实测中重传和恢复均实际发生。
- **净重排与抖动**：浏览器到电脑方向使用 40 ms 有界重排缓冲，最多缓存 32 包；浏览器播放方向交给 NetEq，不重复实现一套抖动缓冲。
- **PLC**：仅在重排超时后缺口仍小于等于 3 帧时补齐；大缺口重置，避免延迟换来的合成音频污染后续录音。
- **静音/DTX**：空载荷 RTP 只推进序列号，不触发 PLC；这解决了静音阶段出现大量虚假解码错误的问题。
- **回退**：UDP 被防火墙拦截或 ICE 失败时仍可走 WSS；WSS/TCP 在高丢包下会队头阻塞，因此回退只保证可用性，不宣称同等弱网性能。

尚未实现或未验证：

- STUN/TURN 和跨 NAT 连接。
- Opus in-band FEC 的实际开启与收益；当前 SDP 中的 `useinbandfec=1` 不能当作已验证功能。
- 基于 RTCP 反馈的码率自适应与编码参数动态调整。
- 真实 Android/iOS 手机、Wi-Fi 射频、锁屏和系统省电策略下的长期稳定性。

## 10. 测试覆盖

已自动化的测试：

- Opus 立体声编码/解码往返。
- Opus 单声道编码/解码往返。
- 序列缺口 1 帧时使用 PLC，重复帧被忽略。
- WebRTC RTP 16 位序列回绕、32 包重排窗口、超时释放和空载荷 DTX 不触发 PLC。
- 编码异常时当前帧发送原 PCM，会话固定降级为 PCM。
- `auto` / `pcm` 模式的 `config` 能力声明。
- WebSocket 文本协商返回 `negotiated`。
- 原有 PCM、心跳、连接槽、WAV 和音频恢复测试继续通过。

手工/本机验证：

- Edge 无头 WebCodecs 编解码与 Go 双向互通。
- Edge 159 + 真实 WASAPI/VB-Cable + Clumsy UDP 丢包的双向 WebRTC 实测，见 [`真机丢包实测.md`](真机丢包实测.md)。
- `go test ./...`、`go vet ./...`、Node 语法检查。
