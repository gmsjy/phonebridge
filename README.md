<p align="center">
  <img src="web/icons/icon-512.png" width="96" alt="PhoneBridge 图标">
</p>

<h1 align="center">PhoneBridge</h1>

<p align="center">
把手机变成电脑的无线音箱和麦克风。<br>
手机无需安装 App，电脑端是一个内嵌网页资源的单文件 Go 服务。
</p>

PhoneBridge 通过局域网 Wi-Fi 在手机浏览器和 Windows 电脑之间传输实时音频。电脑声音经 WASAPI 回环采集后发送到手机播放；手机麦克风音频回传到电脑，可录制为 WAV，也可写入虚拟声卡供会议、语音和直播软件使用。

默认使用 **WebRTC/UDP 承载 Opus 音频**，WSS 保留信令、设备状态、媒体控制以及自动回退。浏览器不支持 WebRTC、ICE 协商失败或 UDP 被拦截时，会自动切回 WSS 上的 PCM/Opus 传输；使用 `--codec pcm` 可完全关闭 Opus 和 WebRTC。

项目以局域网自用为目标：不需要云端服务，不经过公网中转，音频数据只在电脑和手机之间传输。

## 功能特性

- **手机当扬声器**：电脑系统正在播放的声音实时发送到手机。
- **手机当麦克风**：手机麦克风音频实时回传电脑。
- **全双工**：播放和麦克风可以同时工作。
- **WebRTC/UDP 低延迟音频**：电脑端使用 Pion WebRTC 发送/接收 Opus RTP，手机端使用浏览器原生 `RTCPeerConnection`、NetEq 抖动缓冲和 NACK 重传。
- **可选 Opus 与自动回退**：WebRTC 不可用时回退到 WSS；WSS 路径下电脑端使用纯 Go 编码/解码，手机端支持 WebCodecs 时走 Opus，否则使用 PCM。
- **零安装**：手机浏览器扫码即用，也可安装为 PWA。
- **单文件部署**：Go 可执行文件已经内嵌 HTML、JavaScript、图标和音频资源。
- **电脑端降噪**：PCM 原始输入或 Opus 解码后的音频，都在电脑端统一完成轻量人声降噪。
- **多种麦克风落点**：默认保存 WAV；检测到 VB-Cable 时同时写入虚拟声卡。
- **媒体控制**：在手机页面发送电脑系统的播放/暂停媒体键。
- **Party Mode**：最多 4 台手机通过独立的 `/party` 页面加入播放组，支持 mono、left、right 声道绑定、每声道一次 Opus 编码、WebCodecs 解码、服务端时间锚点、AudioWorklet 调度和按设备保存的本机延迟补偿；电脑 `/setup` 页面同步显示 Party 在线设备、声道、编码和丢帧。
- **电脑端设备状态页**：实时显示已连接手机，以及正在使用的采集设备和麦克风输出。
- **USB 网络共享**：自动识别 Android/iPhone USB 共享网卡，优先显示 USB 地址，二维码页可切换多个网络地址。
- **断线恢复**：WebSocket 心跳检测半开连接；虚拟声卡晚启动或中途断开后自动重试。
- **基础安全隔离**：配对令牌、单手机连接、HTTPS、局域网私有防火墙规则。

## 系统架构

```mermaid
flowchart LR
  subgraph PC["Windows 电脑 · phonebridge.exe"]
    OUT["系统播放设备"] -->|WASAPI 回环采集| CAP["SpeakerCapture"]
    CAP --> PIONTX["Pion WebRTC · Opus RTP"]
    PIONRX["Pion OnTrack · 40 ms 重排"] --> DEC["Opus 解码 · 最多 3 帧 PLC"]
    DEC --> SINK["MicSink"]
    SINK --> DEN["电脑端人声降噪"]
    DEN --> WAV["WAV 录音"]
    DEN --> VC["虚拟声卡 · CABLE Input"]
    WS["HTTPS / WSS · 信令 · 状态 · 媒体控制"]
    PAGE["/setup 设备状态页"] -.->|"轮询 /api/status"| WS
  end

  subgraph PHONE["手机浏览器 / PWA"]
    RTCIN["RTCPeerConnection · NetEq"] --> AUDIO["Audio 元素播放"] --> SPK["手机扬声器"]
    MIC["手机麦克风"] --> RTCOUT["RTCPeerConnection · Opus"]
    PLAY["AudioWorklet 播放回退"] --> SPK
    FRAME["AudioWorklet 麦克风回退"] --> WS
  end

  PIONTX -->|"Opus RTP / UDP 50000-50100"| RTCIN
  RTCOUT -->|"Opus RTP / UDP 50000-50100"| PIONRX
  WS <-->|"Offer / Answer · 回退控制 · 媒体控制"| RTCOUT
  WS -.->|"失败时自动回退 PCM / Opus over WSS"| PLAY
```

### 核心技术栈

| 层次 | 技术 |
| --- | --- |
| 电脑端服务 | Go 1.24、标准库 `net/http`、`gorilla/websocket` |
| 实时音频传输 | Pion WebRTC v4、ICE/DTLS/SRTP、Opus RTP、NACK、NetEq（浏览器端） |
| 音频采集与播放 | Windows WASAPI 回环采集、`gen2brain/wasapi` |
| 手机端 | 原生 `RTCPeerConnection`、Web Audio API、AudioWorklet、WebCodecs、WebSocket、Service Worker |
| 音频编码 | WebRTC 路径使用浏览器 Opus 与电脑端 `pion/opus v0.2.0`；WSS 回退路径同样使用 Opus，最终可回退 PCM |
| 二维码 | `skip2/go-qrcode` |
| 资源打包 | Go `embed` |
| 证书 | 自动生成带 SAN 的自签 TLS 证书 |
| 降噪 | 纯 Go 高通滤波 + STFT + 谱 Wiener 增益 |

## 音频参数

WebRTC 主路径使用 RTP 承载 Opus，每个 RTP 包对应一帧 20 ms 音频，不经过下列 WebSocket 二进制消息。下表描述 WSS 回退路径和原有兼容协议：

| 方向 | 消息类型 | 编码 | 参数 | 单帧负载 |
| --- | --- | --- | --- | --- |
| 电脑 → 手机 | `0x01` | PCM | 48 kHz、立体声、16-bit、20 ms | 3840 字节 |
| 电脑 → 手机 | `0x03` | Opus | 48 kHz、立体声、20 ms、目标 96 kbps | 约 240 字节 + 5 字节头 |
| 手机 → 电脑 | `0x02` | PCM | 48 kHz、单声道、16-bit、20 ms | 1920 字节 |
| 手机 → 电脑 | `0x04` | Opus | 48 kHz、单声道、20 ms、目标 48 kbps | 约 100–160 字节 + 5 字节头 |

WebRTC 主路径参数：

- 电脑 → 手机：48 kHz 立体声 Opus，20 ms 帧，目标 96 kbps，编码复杂度 5，开启受限 VBR（`WithConstrainedVBR(true)`，兼顾音乐瞬态与码率峰值约束）。
- 手机 → 电脑：浏览器 WebRTC Opus，约束最大 48 kbps，进入服务端后解码为 48 kHz 单声道 PCM，再交给电脑端降噪。
- 网络定位：仅面向同一局域网，不配置 STUN/TURN；ICE 只收集本机 UDP 候选地址，端口范围固定为 `50000-50100`。
- 抗丢包：协商 NACK 与 RTX；电脑到手机由浏览器 NetEq 处理抖动、重排和隐藏；手机到电脑由 Pion 接收后进入 40 ms 重排缓冲，再由电脑端做最多 3 帧 PLC。

默认策略为 `--codec auto`：支持 WebRTC 的浏览器会先建立 Opus/UDP 音频通道；WSS 只负责信令、设备状态、媒体控制，以及 WebRTC 失败后的自动回退。WSS 回退路径仍会检查 WebCodecs 裸 Opus 支持，电脑端再按方向协商 `opus` 或 `pcm`。`--codec pcm` 同时关闭 WebRTC 和 Opus，固定使用 PCM over WSS。

PCM 模式的原始带宽约为：

- 电脑 → 手机：约 192 kB/s
- 手机 → 电脑：约 96 kB/s

Opus 模式把目标带宽降到约 12 kB/s 和 6 kB/s，适合 Wi-Fi 质量较弱或希望降低排队压力的场景。

## Opus 设计与处理策略

- **兼容协议保留**：`0x01`、`0x02` 的 PCM 格式保持不变；WSS 回退时继续使用 `0x03`、`0x04` Opus 帧，旧客户端只需忽略不认识的 `config` 字段即可继续工作。
- **纯 Go 电脑端**：使用 MIT 许可证的 `pion/opus`，不依赖 CGO、系统 DLL 或 libopus，`CGO_ENABLED=0` 仍可交叉编译。
- **手机端原生编解码**：WebRTC 路径使用浏览器内建 Opus/NetEq；WSS 回退路径使用 WebCodecs 裸 Opus，不引入额外 WASM 文件。若浏览器只提供 Ogg 容器、帧长不是 20 ms 或运行时报错，则立即降级为 PCM。
- **双向独立协商**：`config` 声明服务端能力，手机发送 `negotiate`，服务端返回 `negotiated`。声明的能力只有经过实际配置检查后才启用，避免“声称支持但播放/采集不可用”。
- **NACK 重传实际生效**：Pion 默认只为视频声明 NACK，因此服务端为音频显式注册 NACK feedback，浏览器在 Opus rtpmap 后补充 `a=rtcp-fb:<pt> nack`。实测 10% 丢包时浏览器和 Pion 都会发出 NACK，并产生 RTP 重传。
- **短重排、FEC 优先与 PLC**：手机麦克风 RTP 进入 40 ms、最多 32 包的重排缓冲，短暂乱序不会立即触发 PLC；超出重排时限仍缺失的连续包最多补 3 帧，其中紧邻到达包的最后 1 帧先调用 `DecodeFEC` 尝试恢复，若失败（或更早的缺口帧）使用 `DecodePLC`。`DecodeFEC` 在无 LBRR 时内部按 PLC 隐藏处理且只前进一次状态，不会重复隐藏；更大缺口重置解码状态。统计接口同时提供 `opusFECFrames` 与 `opusPLCFrames`。
- **NetEq 与静音区分**：电脑到手机方向由浏览器 NetEq 负责抖动缓冲、丢包隐藏和播放节奏；浏览器发出的 WebRTC 空载荷 RTP（静音/DTX）只推进序列号，不触发 PLC。
- **下行 CELT 无带内 FEC，改由 `SetLossRate` 抗丢包**：电脑端 Pion `Encode` 只产出 CELT-only 包，而 Opus 带内 FEC（LBRR）只存在于 SILK 帧中，因此下行 SDP 的 `useinbandfec=1` 实际不会携带 FEC；上行（浏览器 → 电脑）语音走 SILK，仍可能携带 LBRR 并被电脑端 `DecodeFEC` 恢复。下行可通过 `--opus-loss-rate` 设置 CELT 预期丢包率（默认 0 不额外折损正常音质）提升抗丢包健壮性，同时保留 NACK、重传和 NetEq。
- **自动回退**：WebRTC 初始化失败、ICE 失败、连接断开超过 3 秒或发送失败时，服务端和浏览器自动切回 WSS PCM/Opus，不要求用户刷新页面。
- **降噪位置不变，但输入形态有取舍**：降噪仍在电脑端 `MicSink` 执行。但手机端启用 Opus 后，电脑看到的是“Opus 解码后的 PCM”，不是原始麦克风 PCM；若优先追求最高保真或最纯粹的降噪输入，可使用 `--codec pcm`。

完整协议、状态机、性能数据和后续演进见 [`docs/Opus设计.md`](docs/Opus设计.md)。

## 运行要求

| 项目 | 要求 |
| --- | --- |
| 电脑系统 | Windows 10 及以上 |
| 电脑网络 | 与手机处于同一局域网 |
| 手机浏览器 | Android Chrome / Edge，或 iOS Safari 14.5+，需支持 AudioWorklet 与 `RTCPeerConnection`；不支持 WebRTC 时回退 WSS，WSS Opus 另需 WebCodecs 裸 Opus |
| 防火墙 | 启动脚本会尝试添加规则，需要管理员权限放行 TCP 8443 与 UDP 50000-50100 入站 |
| USB 网络共享 | 可选，使用数据线开启手机的 USB 网络共享；Windows 可能将其识别为“公用网络”，需切换为专用网络或单独放行防火墙 |
| 虚拟麦克风 | 可选，需要另装 VB-Cable 等虚拟声卡 |
| 从源码构建 | Go 1.24 或更高版本；仓库已包含 `vendor/`，可离线构建 |

Go 版本不需要 Python。仓库中的 `server/`、`requirements.txt` 和 `tools/start.bat` 是早期 Python 实现，保留作兼容参考，不参与 Go 版本运行。

## 快速开始

### 方式一：使用启动脚本

在仓库根目录执行：

```powershell
.\tools\start-go.bat
```

脚本会完成以下工作：

1. 如果 `dist\phonebridge.exe` 不存在，则先执行构建。
2. 尝试为当前 TCP 端口和 WebRTC UDP `50000-50100` 添加 Windows 防火墙私有网络入站规则。
3. 以仓库根目录作为数据目录启动服务。
4. 在终端打印手机访问地址、配对令牌和二维码。

首次添加防火墙规则建议以管理员身份运行终端。如果脚本无法修改防火墙，请在 Windows 弹窗中允许“专用网络”，或手动放行 TCP 端口和 UDP `50000-50100`。UDP 被拦截时仍可回退 WSS，但延迟和抗丢包表现会下降。

### 方式二：手动构建和运行

```powershell
.\tools\build-go.bat
.\dist\phonebridge.exe --port 8443 --data-dir .
```

构建产物是 `dist\phonebridge.exe`。部署到另一台 Windows 电脑时，只需要复制这个可执行文件；手机页面和静态资源已经嵌入其中。

如果直接运行复制过去的 exe：

```powershell
.\phonebridge.exe --port 8443
```

不传 `--data-dir` 时，证书、令牌和录音默认保存在 exe 所在目录。

### 连接手机

1. 在电脑浏览器打开：

   ```text
   https://localhost:8443/setup
   ```

2. 页面左侧显示二维码，右侧每 2 秒刷新一次设备状态。
3. 用手机相机或浏览器扫描二维码。
4. 首次访问会提示证书不受信任，选择 **高级 → 继续前往**。这是自签证书的正常提示。
5. 在手机页面点击 **连接电脑**，再按需点击 **开始播放** 或 **开始说话**。

`/setup` 页面只允许电脑本机访问，避免局域网内其他设备直接读取配对令牌。

### USB 网络共享连接

当 Wi-Fi 不稳定或没有可用路由器时，可以使用手机 USB 网络共享：

1. 用支持数据传输的 USB 线连接手机和电脑。
2. 在手机设置中开启 **USB 网络共享**（Android）或 **个人热点 → USB 共享**（iPhone，Windows 需有对应驱动）。
3. 等待 Windows 出现新的网络适配器。PhoneBridge 会在 5 秒内刷新证书和地址列表，`/setup` 页面会提示刷新。
4. 打开 `https://localhost:8443/setup`，选择标有 **USB 网络共享** 的地址，扫码连接。
5. 如果手机无法打开页面，检查 Windows 是否把该 USB 网络识别为“公用网络”。可将其改为“专用网络”，或以管理员身份放行：

   ```powershell
   New-NetFirewallRule -DisplayName "PhoneBridge USB TCP" -Direction Inbound -Action Allow -Protocol TCP -LocalPort 8443 -Profile Any -RemoteAddress LocalSubnet
   New-NetFirewallRule -DisplayName "PhoneBridge USB WebRTC" -Direction Inbound -Action Allow -Protocol UDP -LocalPort 50000-50100 -Profile Any -RemoteAddress LocalSubnet
   ```

   使用 `--advertise-ip` 可强制对外公布 USB 网卡地址并只让 ICE 使用该接口（请替换为页面显示的实际 USB 地址）：

   ```powershell
   .\dist\phonebridge.exe --advertise-ip 192.168.42.100
   ```

USB 网络共享仍使用同一套 WebRTC/Opus、NACK、NetEq、重排和 PLC；它只替换底层网络接口，不改变音频协议。

## 手机端使用

### 基本操作

1. **连接电脑**：建立 HTTPS WebSocket 连接。
2. **开始播放**：接收电脑声音并输出到手机扬声器。
3. **开始说话**：采集手机麦克风并上传到电脑。
4. **音量滑块**：调整手机端播放音量。
5. **播放 / 暂停**：向电脑发送系统媒体键。

播放和麦克风可以同时启用。

### Party Mode（多设备同步）

1. 在手机主页面点击 **Party Mode · 多设备同步播放**，或直接打开 `/party?token=<令牌>`。
2. 选择 `mono`（左右混合）、`left` 或 `right` 声道，点击 **加入 Party**。
3. 浏览器先突发采样服务器时钟，再按 `ptsMs + leadMs` 的计划时刻播放；RTT、时钟偏移和计划缓冲会显示在页面上。
4. 多台设备使用不同 `deviceId`（页面默认生成并保存在本机）。同一 ID 重连会替换旧会话；最多允许 4 台。
5. 手机扬声器或耳机延迟不同时，用“本机延迟补偿”微调；正数表示该设备更晚播放。

Party Mode 的媒体走独立 WSS 链路，不占用原单机 WebRTC 的 `/ws` 连接槽。浏览器支持 WebCodecs Opus 解码时，服务端按声道以 64 kbit/s 编码一次并扇出；不支持或编码失败时逐设备回退 PCM。Party 页面中的暂停/继续只接受电脑本机回环地址发起的控制，手机不能远程暂停其他设备。

### 安装为 PWA

- **Android Chrome / Edge**：点击页面提示的“安装到主屏幕”，或使用浏览器菜单中的“安装应用 / 添加到主屏幕”。
- **iOS Safari**：点击分享按钮，再选择“添加到主屏幕”。

首次必须使用带 `?token=` 的完整地址打开一次。连接成功后令牌会保存在手机浏览器的 `localStorage` 中，之后从主屏幕启动可以自动重连。

### 锁屏和后台限制

手机浏览器的后台策略由操作系统决定：

- 只播放电脑声音时，部分系统允许锁屏后继续播放，部分系统会暂停页面。
- 使用手机麦克风时必须保持页面在前台，页面会请求屏幕 Wake Lock。
- 页面会循环播放一段无声音频，尽量让系统把页面识别为正在工作的媒体会话。
- 如果手机系统强制结束后台页面，只能保持页面在前台使用。

更完整的边界说明见 [`docs/息屏播放说明.md`](docs/息屏播放说明.md)。

## 电脑端设备状态页

电脑端 `/setup` 页面除二维码外，还提供实时状态：

### 连接设备

- 显示浏览器识别出的设备类型和浏览器，例如 `Android 手机 · Chrome`。
- 显示连接设备的局域网地址。
- 未连接时显示等待扫码状态。
- 二维码页可切换有线局域网、Wi-Fi、USB 网络共享等候选地址。

### 正在使用设备

- **电脑声音采集**：当前通过 WASAPI 回环采集的输出设备。
- **手机麦克风输出**：当前落点，例如 WAV 录音、虚拟声卡或两者。
- **虚拟声卡目标**：启动时检测到的虚拟声卡播放端。
- 连接建立后会显示“启动中”或“正在使用”；断开后显示“未使用”。
- 采集或输出异常时会在页面内显示错误信息。

## 录音与虚拟麦克风

### 保存为 WAV

默认情况下，手机麦克风音频会保存到 `recordings/`：

```text
recordings/phone-mic-YYYYMMDD-HHMMSS.wav
```

文件格式为 48 kHz、单声道、16-bit PCM。增加 `--no-record` 可以关闭录音。

### 注入虚拟声卡

如果希望 QQ、微信、会议或直播软件把手机识别成麦克风，需要安装 VB-Cable 等虚拟声卡驱动：

1. 安装 VB-Cable。
2. 启动 PhoneBridge，程序会自动检测 `CABLE Input` 播放端。
3. 在语音或会议软件中选择 `CABLE Output` 作为录音设备。
4. 如果未被自动识别，可用 `--virtual "CABLE Input"` 指定。

方向说明：PhoneBridge 写入的是虚拟声卡的**播放端**，其他软件读取的是对应的**录音端**。

使用 `--list-devices` 可以查看当前 Windows 可用音频设备。

## 电脑端人声降噪

无论传输使用 WebRTC Opus、WSS Opus 还是 PCM，降噪都统一在电脑端 `MicSink` 中完成，然后再写入 WAV 和虚拟声卡。只有 WSS PCM 模式的输入是原始手机 PCM；WebRTC 和 WSS Opus 模式的输入都是电脑端解码后的 PCM：

```text
手机麦克风 PCM
  -> 90 Hz 高通滤波
  -> 短时傅里叶变换（512 点 FFT，240 帧步进）
  -> 噪声谱估计
  -> 谱 Wiener 增益与频率/时间平滑
  -> 重叠相加
  -> 后置 AGC（包络增益归一，低于底噪门限时冻结增益防呼吸效应）
  -> 软限幅（峰值高于 0.85 渐近压缩，避免硬削波）
  -> WAV 录音 / 虚拟声卡
```

参数和行为：

- 默认开启，默认强度 `0.75`。
- `--denoise-strength 0.75` 可调整强度，范围为 `0` 到 `1`。
- `--no-denoise` 完全关闭降噪。
- 后置 AGC 与软限幅默认开启（`--no-agc` 关闭），放在降噪之后以免抬高底噪干扰噪声学习。
- 手机页“手机端智能降噪”开关（默认关闭，持久化保存）：开启后 `getUserMedia` 启用 `noiseSuppression`（重启当前麦克风音轨生效，WebRTC 会随之 `replaceTrack`），并通过 `mic-dsp` 消息把电脑端降噪强度上限降到 `0.25`；关闭开关或手机断连后自动恢复为 `--denoise-strength` 设定值，避免双重降噪把人声削薄。`echoCancellation` 与 `autoGainControl` 保持关闭。
- 只处理手机麦克风方向，不影响电脑声音回传手机。
- 算法使用纯 Go 实现，不需要 CGO 或外部模型文件。
- 算法本身约增加 10.7 ms 延迟。

这是轻量传统语音增强，不等同于 RNNoise、DeepFilterNet 等神经网络降噪。强噪声环境可适当提高强度；音乐或高保真录音场景建议关闭后对比。

## 媒体播放 / 暂停控制

手机页面的“播放 / 暂停”按钮通过已鉴权 WebSocket 发送：

```json
{"type":"media-control","action":"toggle"}
```

电脑端通过 Windows `SendInput` 注入全局媒体键 `VK_MEDIA_PLAY_PAUSE`，然后把执行结果返回手机。

使用条件：

- 电脑端必须运行在正常的交互式桌面会话中，不能作为 Windows 服务或受限沙箱进程运行。
- 系统中需要有正在响应媒体键的播放器或浏览器媒体会话。
- 某些播放器未注册系统媒体会话时，媒体键不会产生可见效果。

## 命令行参数

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `--port` | `8443` | HTTPS / WSS 监听端口 |
| `--host` | `0.0.0.0` | 监听地址 |
| `--speaker` | 空 | 指定回环采集的输出设备名称或关键字；为空时使用系统默认输出 |
| `--virtual` | 空 | 指定虚拟声卡播放端名称或关键字；为空时自动检测 |
| `--no-virtual` | `false` | 禁用虚拟声卡自动检测和写入 |
| `--no-record` | `false` | 不把手机麦克风保存为 WAV |
| `--no-denoise` | `false` | 关闭电脑端人声降噪 |
| `--denoise-strength` | `0.75` | 降噪强度，范围 `0..1` |
| `--no-agc` | `false` | 关闭麦克风后置 AGC 与软限幅 |
| `--opus-loss-rate` | `0` | 扬声器 Opus CELT 预期丢包率（`0..100`），0 表示不设置 |
| `--codec` | `auto` | `auto`：优先 WebRTC/UDP Opus，失败回退 WSS Opus/PCM；`pcm`：完全关闭 Opus 和 WebRTC |
| `--data-dir` | exe 所在目录 | 证书、令牌和录音的根目录 |
| `--token` | 自动生成 | 使用固定配对令牌 |
| `--advertise-ip` | 空 | 强制公布指定 IPv4（例如 Android USB 网络共享地址）；同时将该网卡作为 WebRTC ICE 候选 |
| `--list-devices` | `false` | 列出可用音频设备后退出 |

示例：

```powershell
.\dist\phonebridge.exe --port 9443 --data-dir D:\PhoneBridgeData
.\dist\phonebridge.exe --speaker "Realtek"
.\dist\phonebridge.exe --denoise-strength 0.6
.\dist\phonebridge.exe --codec pcm
.\dist\phonebridge.exe --advertise-ip 192.168.42.100
.\dist\phonebridge.exe --no-record
.\dist\phonebridge.exe --list-devices
```

## HTTP 与 WebSocket 协议

### HTTP 端点

| 路径 | 访问限制 | 用途 |
| --- | --- | --- |
| `/` | 无 | 手机端页面 |
| `/setup` | 仅电脑本机回环地址 | 二维码和设备状态页 |
| `/api/status` | 需要 `X-Bridge-Token` | JSON 运行状态 |
| `/ws` | 需要令牌 | WebSocket 信令、状态、媒体控制及音频回退通道 |
| `/party` | 页面无；WebSocket 需要令牌 | Party Mode 页面与独立多设备播放通道 |
| `/static/*` | 无 | 内嵌静态资源 |
| `/manifest.json` | 无 | PWA 清单 |
| `/sw.js` | 无 | Service Worker |

### WebSocket 消息

| 方向 | 类型 | 内容 |
| --- | --- | --- |
| 服务端 → 手机 | 文本 | `config`：采样率、通道数、帧大小、协议版本、可用编码 |
| 服务端 → 手机 | 二进制 | `0x01` + 立体声 16-bit PCM |
| 手机 → 服务端 | 二进制 | `0x02` + 单声道 16-bit PCM |
| 服务端 → 手机 | 二进制 | `0x03` + 4 字节大端序列号 + 裸 Opus 包 |
| 手机 → 服务端 | 二进制 | `0x04` + 4 字节大端序列号 + 裸 Opus 包 |
| 手机 → 服务端 | 文本 | `negotiate` / `speaker`、`mic` 两个方向请求 `pcm` 或 `opus` |
| 服务端 → 手机 | 文本 | `negotiated` / 返回最终确认的两个方向编码 |
| 手机 → 服务端 | 文本 | `webrtc-offer` / 建立 WebRTC 音频通道的 SDP offer |
| 服务端 → 手机 | 文本 | `webrtc-answer` / SDP answer 及 UDP 端口范围 |
| 服务端 → 手机 | 文本 | `webrtc-ready` / WebRTC 音频通道已连接 |
| 手机 → 服务端 | 文本 | `webrtc-fallback` / 请求关闭 WebRTC 并回退 WSS |
| 服务端 → 手机 | 文本 | `webrtc-fallback` / 通知页面回退 WSS 及原因 |
| 手机 → 服务端 | 文本 | `ping` |
| 服务端 → 手机 | 文本 | `pong` |
| 手机 → 服务端 | 文本 | `media-control` / `toggle` |
| 手机 → 服务端 | 文本 | `mic-dsp` / `noiseSuppression`：上报手机端浏览器降噪开关，请求联动降低电脑端降噪强度 |
| 服务端 → 手机 | 文本 | `mic-dsp`：返回当前生效的电脑端 `denoiseStrength` |

握手行为：

- 令牌错误：HTTP `403`。
- 已有手机连接：HTTP `409`，同一时间只允许一台手机。
- 服务端每 15 秒发送 WebSocket 协议 Ping；45 秒内未收到消息和 Pong 时清理连接。
- WebRTC 连接成功后，音频改走 UDP，WSS 上的 `0x01`/`0x02`/`0x03`/`0x04` 媒体消息停止发送。
- 未发送 `negotiate` 的旧客户端保持 PCM；协商失败、浏览器配置不支持或运行时编解码出错时，单个方向自动回到 PCM。

### Party Mode 协议

- 连接：`/party?token=<令牌>&deviceId=<ID>&channel=mono|left|right&codec=pcm|opus`。
- 文本状态：`party-state`，包含 `epoch`、`playing`、`positionMs`、`anchorServerMs`、`leadMs`、可用 `codecs` 和每台设备的 `channel/codec`。
- 时钟：客户端发送 `clock-ping {t0}`，服务端返回 `clock-pong {t0,t1,t2}`；客户端用 `t3` 计算 RTT 和 offset。
- 媒体：二进制帧以 `PBR1` 开头，头长 28 字节，包含 `epoch`、`seq`、`ptsMs`、采样率、声道编号和编码编号；载荷为 raw Opus 包或 16-bit little-endian 单声道 PCM。
- 编解码回退：客户端发现 WebCodecs 解码失败时发送 `party-codec {codec:"pcm"}`；服务端编码失败时也会立即把对应声道设备切回 PCM 并广播新状态。
- 暂停/继续：仅电脑回环地址页面可发送 `party-control`；继续播放会递增 `epoch`，旧队列由 Worklet 清空。
- 单设备发送队列有界，慢设备只丢弃自己的旧帧；状态和时钟控制消息优先于普通音频帧。

## 稳定性与恢复

- 旧连接先执行音频清理并等待停止流程，再释放唯一连接槽，避免快速重连时新旧音频链路互相干扰。
- 手机端在 15 秒内没有收到任何消息时主动关闭连接并进入指数退避重连。
- WebRTC 连接失败、断开超过 3 秒或发送失败时自动关闭 PeerConnection 并切回 WSS；页面仍可继续收发音频。
- 服务端为每个 WebRTC 会话串行使用 Opus 编码器，避免并发写轨道；旧 PeerConnection 先关闭再替换，WSS 断开时同步清理。
- PartyHub 按 `deviceId` 注册设备，重连替换旧会话；旧连接的迟到清理不会删除新会话。
- Party 的每个设备拥有独立的控制/音频队列，队列满时丢旧帧，不阻塞 WASAPI 回调和其他设备。
- Party 客户端保留低 RTT 时钟样本，发现大漂移或休眠恢复时重新锚定时间线并清空 Worklet 旧块。
- Party 同一时间只对每个活跃声道编码一次 Opus，多台同声道设备共享同一 payload；慢设备丢帧和 Opus 失败回退互不影响其他设备。
- 状态接口请求带 2.5 秒超时且不会重叠执行，避免弱网下堆积请求。
- USB 网络共享插入或网络变化后，证书管理器和 `/setup` 地址列表会自动刷新；旧连接不会中断。
- WSS 回退路径中，电脑到手机的发送队列限制为 16 帧（约 320 ms），拥塞时丢弃最旧帧，避免延迟持续累积。
- 手机麦克风帧先进入独立的 16 帧处理队列，再由单线程完成降噪、录音和虚拟声卡输出，避免磁盘或降噪阻塞网络读循环。
- WebRTC 麦克风接收使用 40 ms、最多 32 包的重排缓冲；超时缺口最多补齐 3 帧（最后 1 帧先尝试 `DecodeFEC` 再回退 `DecodePLC`，其余直接用 PLC），更大缺口重置解码器。WSS Opus 回退路径同样最多补齐 3 个连续序列缺口，重复包直接丢弃。
- Opus 编解码发生配置不兼容、Ogg 容器误输出、非 20 ms 帧或运行时错误时，只把对应方向降回 PCM，不中断另一方向和连接。
- 手机端 Opus 发送缓冲阈值收紧为 8 KiB，避免压缩后码率较低却在发送队列中积压秒级延迟。
- WSS 回退路径的手机播放缓冲在连续欠载时提高目标缓冲；链路恢复稳定后逐步降回 60 ms。WebRTC 主路径使用浏览器 NetEq 自适应。
- 虚拟声卡未安装、被占用或中途断开时，以 0.5 秒到 5 秒的退避间隔自动重试，恢复后丢弃断线期间积压的旧麦克风帧。
- 麦克风上行在浏览器发送缓冲超过 128 KiB 时暂停投递新帧，防止弱网下无界积压。
- 手机页面回到前台时，会尝试恢复被系统挂起的 `AudioContext`，并立即检查或重建已关闭的连接。
- WAV 头最多每秒刷新一次，并在正常关闭时写入最终长度，减少录音期间的磁盘写入次数。
- WAV 写入失败后停止继续写录音文件，避免持续写入已失败的目标。
- 服务退出时停止接收新连接，并主动关闭当前手机连接和音频链路。

## 延迟与设计取舍

当前 WebRTC 路径在本机真实音频链路上的端到端 P50 延迟约为：电脑到手机 **195–213 ms**、手机到电脑 WAV **126–140 ms**；10% UDP 丢包时分别约为 **213 ms**（P95 227 ms）和 **126 ms**（P95 170 ms）。

旧 WSS/TCP 路径在 10% 丢包时：更早未加固版本的电脑到手机 P50 约 637 ms、麦克风最大约 2.21 秒；加固后版本的电脑到手机 P50 约 274 ms，麦克风 P95/最大约 373/410 ms。迁移后对应尾延迟明显下降，详见 [`docs/真机丢包实测.md`](docs/真机丢包实测.md)。

延迟主要来自：

| 环节 | 典型影响 |
| --- | --- |
| 20 ms 音频分帧 | 约 20 ms |
| 浏览器 NetEq 抖动缓冲 | 由浏览器按网络情况自适应，通常几十毫秒 |
| 手机 AudioContext / 系统音频输出 | 本次实测约 45–55 ms，取决于设备 |
| Wi-Fi 传输和调度抖动 | 仍是最不可控环节，受信号、路由器和手机省电策略影响 |
| Opus 编解码（启用时） | 电脑端单帧 CPU 约 0.04–0.24 ms；额外算法/浏览器缓冲因设备而异 |
| 电脑端降噪 | 约 10.7 ms，仅影响麦克风方向 |
| Go 服务内部复制与队列 | 通常小于数毫秒 |

**最大延迟来源通常是 Wi-Fi 抖动和手机浏览器缓冲策略，而不是 Go 服务本身。**

迁移到 WebRTC 后，Go 服务内部不再是主要瓶颈；但手机扬声器、蓝牙耳机、系统省电和 Wi-Fi 射频仍会显著影响最终体验，仍需真实手机复测。

项目做出的主要取舍：

- WebRTC/UDP 为默认主路径；UDP 被拦截或协商失败时自动回退 WSS，不把兼容性押在单一路径上。
- 使用 Wi-Fi 而不是蓝牙，因为需要同时支持“电脑声音到手机”和“手机麦克风到电脑”两个方向。
- 降噪放在电脑端，手机只负责采集和播放，便于统一调参和后续替换算法。
- 同一时间只服务一台手机，避免多路音频争抢和路由复杂度。
- 不提供公网中转，降低延迟、带宽成本和隐私风险。

本项目适合听歌、看视频、语音通话和会议辅助；**不适合对延迟敏感的音游、乐器监听或专业实时监听**。

## 安全与隐私

- 所有音频都在局域网内直接传输，不经过第三方服务器。
- 默认生成 128-bit 随机配对令牌，保存在 `certs/token`。
- `/setup` 只接受电脑回环地址访问。
- `/api/status` 需要令牌请求头。
- WebSocket 握手校验令牌，并限制同一时间只有一个手机连接。
- 服务使用自动生成的自签证书，因此首次连接会出现浏览器证书警告。
- 程序使用 TLS 1.2 及以上版本。
- 录音文件只保存在用户指定的数据目录。

注意事项：

- **不要把端口映射到公网，也不要在不可信网络中运行。**
- 自签证书只用于满足局域网麦克风权限的安全上下文要求，不提供受信任 CA 的身份保证。
- 不要提交或分享 `certs/`、`token`、证书私钥和 `recordings/`。
- 更换或泄露令牌后，停止服务并删除 `certs/token`，或使用 `--token` 指定新令牌。

## 数据目录

默认数据结构：

```text
<data-dir>/
├── certs/
│   ├── cert.pem
│   ├── key.pem
│   └── token
└── recordings/
    └── phone-mic-*.wav
```

仓库的 `.gitignore` 已排除运行时生成的证书、令牌、录音、构建产物、Go 工具链和 Python 虚拟环境。公开发布前仍应检查提交列表，避免误提交个人环境文件。

## 目录结构

| 路径 | 说明 |
| --- | --- |
| `goserver/main.go` | 参数解析、证书、令牌、HTTPS 服务和生命周期 |
| `goserver/bridge.go` | HTTP 路由、WebSocket 协议、连接状态和音频队列 |
| `goserver/party.go` | Party Mode 设备注册、声道处理、时间锚点、时钟同步和多设备扇出 |
| `goserver/audio_codec.go` | Opus 会话、PCM 回退、序列号、PLC 和帧编解码 |
| `goserver/webrtc.go` | WebRTC PeerConnection、Opus RTP、NACK、重排缓冲和 WSS 回退 |
| `goserver/webrtc_test.go` | RTP 序列回绕、重排缓冲、DTX 空包等测试 |
| `goserver/network.go` | 网络地址枚举、USB/有线/Wi-Fi 分类、优先级排序和手动地址覆盖 |
| `goserver/network_windows.go` | Windows 适配器描述读取 |
| `goserver/network_other.go` | 非 Windows 网络信息占位 |
| `goserver/audio_windows.go` | WASAPI 回环采集、虚拟声卡输出、设备枚举 |
| `goserver/audio_stub.go` | 非 Windows 编译占位 |
| `goserver/denoise.go` | 电脑端高通滤波和谱降噪 |
| `goserver/wav.go` | 16-bit PCM WAV 写入 |
| `goserver/certs.go` | 自签证书生成与复用 |
| `goserver/setup.go` | 电脑端二维码和设备状态页 |
| `goserver/media_windows.go` | Windows 媒体键控制 |
| `web/app.js` | 手机端连接、播放、麦克风和 PWA 逻辑 |
| `web/worklet.js` | 播放环形缓冲和麦克风分帧 AudioWorklet |
| `web/party.html`、`web/party.js` | Party Mode 页面、重连、时钟采样和帧调度 |
| `web/party-sync.js`、`web/party-worklet.js` | 时钟/时间线纯函数和样本级单声道播放 Worklet |
| `web/index.html` | 手机端界面 |
| `web/sw.js`、`web/manifest.json` | PWA 离线壳和应用清单 |
| `web/assets.go` | 将手机端资源嵌入 Go 二进制 |
| `tools/build-go.bat` | 构建单文件 Go 服务 |
| `tools/start-go.bat` | 一键构建、放行防火墙并启动 |
| `vendor/` | Go 依赖源码和许可证，用于离线构建 |
| `server/` | 早期 Python 实现，仅作兼容参考 |
| `docs/` | 需求、技术路线、降噪和 APK 方案调研 |

## 开发与测试

安装 Go 1.24 或更高版本后，在仓库根目录执行：

```powershell
go test ./...
go vet ./...
go test ./goserver -run '^$' -bench 'BenchmarkOpus' -benchmem
.\tools\build-go.bat
```

仓库包含 `vendor/`，Go 1.24 默认使用 vendored 依赖，不需要联网下载模块。Opus/WebRTC 单元测试覆盖 PCM/Opus 双向往返、序列缺口 PLC、重复包、编码失败回退、RTP 16 位序列回绕、重排缓冲和空载荷 DTX。

手机端 JavaScript 语法检查：

```powershell
node --check web/app.js
node --check web/worklet.js
node --check web/sw.js
node --check web/party.js
node --check web/party-sync.js
node --check web/party-worklet.js
node tools/test_party_sync.cjs
node tools/test_party_worklet.cjs
node tools/simulate_party.cjs
```

启动实际 HTTPS 服务后，可用 Playwright + Edge/Chrome 跑两页面 Party 冒烟测试：

```powershell
python tools/test_party_browser.py --base-url https://127.0.0.1:18443 --token <令牌> --require-opus
python tools/test_party_browser.py --base-url https://127.0.0.1:18443 --token <令牌> --require-pcm
```

第二条命令需要服务端以 `--codec pcm` 启动。

仓库 `tools/` 保留基础静态校验和客户端脚本，需要 Python 环境和 `requirements.txt` 中的依赖：

```powershell
python -m pip install -r requirements.txt
python tools\verify_static.py
python tools\test_client.py --token <令牌>
python tools\test_speaker.py --token <令牌>
```

部分 Windows 音频和媒体键测试依赖本机设备、正常桌面会话及交互式权限，在 CI 或无音频设备的服务器上可能需要跳过。

WebRTC 丢包矩阵还需要 Playwright、`sounddevice`、Clumsy/WinDivert 和真实音频设备，当前未纳入默认 CI；测试环境、方法和结果见 [`docs/真机丢包实测.md`](docs/真机丢包实测.md)。

## 已知限制

- 电脑端音频采集、虚拟声卡输出和媒体键目前只支持 Windows。
- 原 `/ws` 单机模式同一时间仍只允许一台手机；`/party` 模式最多 4 台设备，当前使用 WSS + Opus/PCM，不包含 WebRTC DataChannel、Encoded Transform、FEC 或 PLC。
- 手机浏览器必须通过 HTTPS 才能获得麦克风权限，首次需要接受自签证书。
- WSS 回退路径的 Opus 依赖浏览器 WebCodecs 的裸 Opus 支持；不支持时保持 PCM。WebRTC 主路径使用浏览器内建 Opus，不依赖 WebCodecs。
- 当前为同一局域网直连，未配置 STUN/TURN，跨网段或 NAT 场景不在支持范围内。
- 电脑端下行编码为 CELT-only，不携带 SILK LBRR（带内 FEC），下行抗丢包依赖 NACK/重传、NetEq、重排、`SetLossRate`（可选）与接收端 NetEq 隐藏；上行缺口最后 1 帧会先尝试 `DecodeFEC`，失败退回 PLC。
- PWA 的息屏播放和后台稳定性受手机系统影响，无法保证所有品牌一致。
- Party Mode 的时间线测试和 120 秒网络模拟不等价于真实手机声学同步；手机扬声器、耳机和蓝牙硬件延迟仍需逐台校准。
- 浏览器无法可靠地在锁屏后持续采集麦克风。
- 降噪是轻量传统算法，不是神经网络模型；强噪声环境效果有限。
- 依赖局域网或 USB 网络共享质量，Wi-Fi 抖动会造成延迟和欠载；USB 共享需要手机支持且 Windows 网络配置文件允许入站。
- 没有公网穿透、账号体系、多设备管理和企业级审计能力。

## 设计文档

- [`docs/需求与技术路线.md`](docs/需求与技术路线.md)：功能需求、音频参数、通信协议和线程模型。
- [`docs/方案设计.md`](docs/方案设计.md)：方案选型、系统架构、延迟预算和蓝牙对比。
- [`docs/Go重写与降噪.md`](docs/Go重写与降噪.md)：Go 版本结构和电脑端降噪实现。
- [`docs/Opus设计.md`](docs/Opus设计.md)：Opus 协商、帧格式、PLC、回退、性能和演进方案。
- [`docs/真机丢包实测.md`](docs/真机丢包实测.md)：WebRTC 迁移前后在真实 WASAPI/VB-Cable/Edge 链路和 UDP 丢包下的实测对比。
- [`docs/无线链路调研.md`](docs/无线链路调研.md)：蓝牙/LE Audio、USB 网络共享、5/6 GHz Wi-Fi、Wi-Fi Direct 等链路可行性与优先级。
- [`docs/Party模式同步调研.md`](docs/Party模式同步调研.md)：多设备同步、时钟漂移、AudioWorklet 时间线调度、WebRTC/WebCodecs 传输方案对比。
- [`docs/息屏播放说明.md`](docs/息屏播放说明.md)：PWA 锁屏播放和后台采集的能力边界。
- [`docs/APK方案评估.md`](docs/APK方案评估.md)：原生 Android 客户端的可行性和成本评估。

## 项目定位

PhoneBridge 是一个面向局域网自用场景的实时音频桥接工具，不是公网远程音频平台。公开部署或二次开发前，请根据实际网络环境补充访问控制、证书管理、日志脱敏和持续集成测试。

## 许可证

本项目采用 [MIT License](LICENSE)。
