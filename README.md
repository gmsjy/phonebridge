<p align="center">
  <img src="web/icons/icon-512.png" width="96" alt="PhoneBridge 图标">
</p>

<h1 align="center">PhoneBridge</h1>

<p align="center">
把手机变成电脑的无线音箱和麦克风。<br>
手机无需安装 App，电脑端是一个内嵌网页资源的单文件 Go 服务。
</p>

PhoneBridge 通过局域网 Wi-Fi 在手机浏览器和 Windows 电脑之间传输实时音频。电脑声音经 WASAPI 回环采集后发送到手机播放；手机麦克风音频回传到电脑，可录制为 WAV，也可写入虚拟声卡供会议、语音和直播软件使用。传输默认保持 PCM，并在手机端确认支持 WebCodecs 时自动协商 Opus。

项目以局域网自用为目标：不需要云端服务，不经过公网中转，音频数据只在电脑和手机之间传输。

## 功能特性

- **手机当扬声器**：电脑系统正在播放的声音实时发送到手机。
- **手机当麦克风**：手机麦克风音频实时回传电脑。
- **全双工**：播放和麦克风可以同时工作。
- **可选 Opus**：电脑端使用纯 Go 编码/解码；手机端支持 WebCodecs 时自动协商，否则无缝回退 PCM。
- **零安装**：手机浏览器扫码即用，也可安装为 PWA。
- **单文件部署**：Go 可执行文件已经内嵌 HTML、JavaScript、图标和音频资源。
- **电脑端降噪**：PCM 原始输入或 Opus 解码后的音频，都在电脑端统一完成轻量人声降噪。
- **多种麦克风落点**：默认保存 WAV；检测到 VB-Cable 时同时写入虚拟声卡。
- **媒体控制**：在手机页面发送电脑系统的播放/暂停媒体键。
- **电脑端设备状态页**：实时显示已连接手机，以及正在使用的采集设备和麦克风输出。
- **断线恢复**：WebSocket 心跳检测半开连接；虚拟声卡晚启动或中途断开后自动重试。
- **基础安全隔离**：配对令牌、单手机连接、HTTPS、局域网私有防火墙规则。

## 系统架构

```mermaid
flowchart LR
  subgraph PC["Windows 电脑 · phonebridge.exe"]
    OUT["系统播放设备"] -->|WASAPI 回环采集| CAP["SpeakerCapture"]
    CAP -->|"0x01 PCM / 0x03 Opus"| SRV["HTTPS / WSS 服务"]
    SRV -->|"0x02 PCM / 0x04 Opus"| SINK["MicSink"]
    SINK --> DEN["电脑端人声降噪"]
    DEN --> WAV["WAV 录音"]
    DEN --> VC["虚拟声卡 · CABLE Input"]
    PAGE["/setup 设备状态页"] -.->|"轮询 /api/status"| SRV
  end

  subgraph PHONE["手机浏览器 / PWA"]
    MIC["手机麦克风"] --> FRAME["AudioWorklet · 20 ms 分帧"]
    PLAY["AudioWorklet · 环形缓冲"] --> SPK["手机扬声器"]
  end

  SRV -->|"0x01 PCM / 0x03 Opus"| PLAY
  FRAME -->|"0x02 PCM / 0x04 Opus"| SRV
  PLAY -.->|"控制消息 JSON"| SRV
```

### 核心技术栈

| 层次 | 技术 |
| --- | --- |
| 电脑端服务 | Go 1.24、标准库 `net/http`、`gorilla/websocket` |
| 音频采集与播放 | Windows WASAPI 回环采集、`gen2brain/wasapi` |
| 手机端 | Web Audio API、AudioWorklet、WebCodecs、WebSocket、Service Worker |
| 音频编码 | 电脑端 `pion/opus v0.2.0` 纯 Go 实现；手机端浏览器原生 WebCodecs；PCM 自动回退 |
| 二维码 | `skip2/go-qrcode` |
| 资源打包 | Go `embed` |
| 证书 | 自动生成带 SAN 的自签 TLS 证书 |
| 降噪 | 纯 Go 高通滤波 + STFT + 谱 Wiener 增益 |

## 音频参数

| 方向 | 消息类型 | 编码 | 参数 | 单帧负载 |
| --- | --- | --- | --- | --- |
| 电脑 → 手机 | `0x01` | PCM | 48 kHz、立体声、16-bit、20 ms | 3840 字节 |
| 电脑 → 手机 | `0x03` | Opus | 48 kHz、立体声、20 ms、目标 96 kbps | 约 240 字节 + 5 字节头 |
| 手机 → 电脑 | `0x02` | PCM | 48 kHz、单声道、16-bit、20 ms | 1920 字节 |
| 手机 → 电脑 | `0x04` | Opus | 48 kHz、单声道、20 ms、目标 48 kbps | 约 100–160 字节 + 5 字节头 |

默认策略为 `--codec auto`：服务端声明支持 `pcm` 和 `opus`，手机端只有在 `AudioEncoder`/`AudioDecoder.isConfigSupported()` 确认支持裸 Opus 后才请求协商；协商以方向为单位，任一方向失败只回退该方向。旧版页面、不支持 WebCodecs 的浏览器以及 `--codec pcm` 模式继续使用原有 PCM 消息。

PCM 模式的原始带宽约为：

- 电脑 → 手机：约 192 kB/s
- 手机 → 电脑：约 96 kB/s

Opus 模式把目标带宽降到约 12 kB/s 和 6 kB/s，适合 Wi-Fi 质量较弱或希望降低排队压力的场景。

## Opus 设计与处理策略

- **不替换 PCM，而是能力协商**：`0x01`、`0x02` 的 PCM 格式保持不变；新增 `0x03`、`0x04` 两种自描述帧，旧客户端只需忽略不认识的 `config` 字段即可继续工作。
- **纯 Go 电脑端**：使用 MIT 许可证的 `pion/opus`，不依赖 CGO、系统 DLL 或 libopus，`CGO_ENABLED=0` 仍可交叉编译。
- **手机端原生编解码**：使用浏览器 WebCodecs 的裸 Opus 模式，不引入额外 WASM 文件。若浏览器只提供 Ogg 容器、帧长不是 20 ms 或运行时报错，则立即降级为 PCM。
- **双向独立协商**：`config` 声明服务端能力，手机发送 `negotiate`，服务端返回 `negotiated`。声明的能力只有经过实际配置检查后才启用，避免“声称支持但播放/采集不可用”。
- **序列号与 PLC**：Opus 帧头包含 32 位大端序列号。电脑端解码手机音频时，最多对 3 个连续缺口做 Opus PLC；更大的缺口重置解码状态，避免一次卡顿膨胀成数百毫秒合成音频。
- **不把 FEC/DTX 当作弱网银弹**：当前音频承载在 WebSocket/TCP over TLS 上，丢包由 TCP 重传并表现为队头阻塞，应用层看不到独立丢包事件。第一阶段禁用 DTX/FEC，优先做有界队列、序列号、PLC 和 PCM 回退；真正的弱网抗丢包需要后续引入 WebRTC/QUIC 或 UDP 音频通道。
- **降噪位置不变，但输入形态有取舍**：降噪仍在电脑端 `MicSink` 执行。但手机端启用 Opus 后，电脑看到的是“Opus 解码后的 PCM”，不是原始麦克风 PCM；若优先追求最高保真或最纯粹的降噪输入，可使用 `--codec pcm`。

完整协议、状态机、性能数据和后续演进见 [`docs/Opus设计.md`](docs/Opus设计.md)。

## 运行要求

| 项目 | 要求 |
| --- | --- |
| 电脑系统 | Windows 10 及以上 |
| 电脑网络 | 与手机处于同一局域网 |
| 手机浏览器 | Android Chrome / Edge，或 iOS Safari 14.5+，需支持 AudioWorklet；Opus 另需支持 WebCodecs 裸 Opus，否则自动使用 PCM |
| 防火墙 | 首次自动添加规则时需要管理员权限 |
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
2. 尝试为当前端口添加 Windows 防火墙私有网络入站规则。
3. 以仓库根目录作为数据目录启动服务。
4. 在终端打印手机访问地址、配对令牌和二维码。

首次添加防火墙规则建议以管理员身份运行终端。如果脚本无法修改防火墙，请在 Windows 弹窗中允许“专用网络”，或手动放行 TCP 端口。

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

## 手机端使用

### 基本操作

1. **连接电脑**：建立 HTTPS WebSocket 连接。
2. **开始播放**：接收电脑声音并输出到手机扬声器。
3. **开始说话**：采集手机麦克风并上传到电脑。
4. **音量滑块**：调整手机端播放音量。
5. **播放 / 暂停**：向电脑发送系统媒体键。

播放和麦克风可以同时启用。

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

无论传输使用 PCM 还是 Opus，降噪都统一在电脑端 `MicSink` 中完成，然后再写入 WAV 和虚拟声卡。PCM 模式输入是原始手机 PCM；Opus 模式输入是电脑端解码后的 PCM：

```text
手机麦克风 PCM
  -> 90 Hz 高通滤波
  -> 短时傅里叶变换（512 点 FFT，240 帧步进）
  -> 噪声谱估计
  -> 谱 Wiener 增益与频率/时间平滑
  -> 重叠相加
  -> WAV 录音 / 虚拟声卡
```

参数和行为：

- 默认开启，默认强度 `0.75`。
- `--denoise-strength 0.75` 可调整强度，范围为 `0` 到 `1`。
- `--no-denoise` 完全关闭降噪。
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
| `--codec` | `auto` | `auto`：手机支持时协商 Opus；`pcm`：完全关闭 Opus |
| `--data-dir` | exe 所在目录 | 证书、令牌和录音的根目录 |
| `--token` | 自动生成 | 使用固定配对令牌 |
| `--list-devices` | `false` | 列出可用音频设备后退出 |

示例：

```powershell
.\dist\phonebridge.exe --port 9443 --data-dir D:\PhoneBridgeData
.\dist\phonebridge.exe --speaker "Realtek"
.\dist\phonebridge.exe --denoise-strength 0.6
.\dist\phonebridge.exe --codec pcm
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
| `/ws` | 需要令牌 | WebSocket 音频和控制通道 |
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
| 手机 → 服务端 | 文本 | `ping` |
| 服务端 → 手机 | 文本 | `pong` |
| 手机 → 服务端 | 文本 | `media-control` / `toggle` |

握手行为：

- 令牌错误：HTTP `403`。
- 已有手机连接：HTTP `409`，同一时间只允许一台手机。
- 服务端每 15 秒发送 WebSocket 协议 Ping；45 秒内未收到消息和 Pong 时清理连接。
- 未发送 `negotiate` 的旧客户端保持 PCM；协商失败、浏览器配置不支持或运行时编解码出错时，单个方向自动回到 PCM。

## 稳定性与恢复

- 旧连接先执行音频清理并等待停止流程，再释放唯一连接槽，避免快速重连时新旧音频链路互相干扰。
- 手机端在 15 秒内没有收到任何消息时主动关闭连接并进入指数退避重连。
- 状态接口请求带 2.5 秒超时且不会重叠执行，避免弱网下堆积请求。
- 电脑到手机的发送队列限制为 16 帧（约 320 ms），拥塞时丢弃最旧帧，避免延迟持续累积。
- 手机麦克风帧先进入独立的 16 帧处理队列，再由单线程完成降噪、录音和虚拟声卡输出，避免磁盘或降噪阻塞 WebSocket 读循环。
- Opus 上行最多补齐 3 个连续序列缺口，缺口过大时重置解码器；重复包直接丢弃，避免错误状态持续累积。
- Opus 编解码发生配置不兼容、Ogg 容器误输出、非 20 ms 帧或运行时错误时，只把对应方向降回 PCM，不中断另一方向和连接。
- 手机端 Opus 发送缓冲阈值收紧为 8 KiB，避免压缩后码率较低却在发送队列中积压秒级延迟。
- 手机播放缓冲在连续欠载时提高目标缓冲；链路恢复稳定后逐步降回 60 ms，兼顾连续性和延迟。
- 虚拟声卡未安装、被占用或中途断开时，以 0.5 秒到 5 秒的退避间隔自动重试，恢复后丢弃断线期间积压的旧麦克风帧。
- 麦克风上行在浏览器发送缓冲超过 128 KiB 时暂停投递新帧，防止弱网下无界积压。
- 手机页面回到前台时，会尝试恢复被系统挂起的 `AudioContext`，并立即检查或重建已关闭的连接。
- WAV 头最多每秒刷新一次，并在正常关闭时写入最终长度，减少录音期间的磁盘写入次数。
- WAV 写入失败后停止继续写录音文件，避免持续写入已失败的目标。
- 服务退出时停止接收新连接，并主动关闭当前手机连接和音频链路。

## 延迟与设计取舍

典型局域网下，端到端延迟约为 **60–140 ms**。延迟主要来自：

| 环节 | 典型影响 |
| --- | --- |
| 20 ms 音频分帧 | 约 20 ms |
| 手机 AudioWorklet 播放缓冲 | 初始 60 ms，抖动时自适应升高，最高约 200 ms |
| Wi-Fi 传输和调度抖动 | 变化最大，受信号、路由器和手机省电策略影响 |
| Opus 编解码（启用时） | 电脑端单帧 CPU 约 0.04–0.24 ms；额外算法/浏览器缓冲因设备而异 |
| 电脑端降噪 | 约 10.7 ms，仅影响麦克风方向 |
| Go 服务内部复制与队列 | 通常小于数毫秒 |

**最大延迟来源通常是 Wi-Fi 抖动和手机浏览器缓冲策略，而不是 Go 服务本身。**

项目做出的主要取舍：

- PCM 保持为默认回退；支持 WebCodecs 时使用 Opus 降低带宽和 Wi-Fi 排队压力，不把兼容性押在编解码器上。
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
| `goserver/audio_codec.go` | Opus 会话、PCM 回退、序列号、PLC 和帧编解码 |
| `goserver/audio_windows.go` | WASAPI 回环采集、虚拟声卡输出、设备枚举 |
| `goserver/audio_stub.go` | 非 Windows 编译占位 |
| `goserver/denoise.go` | 电脑端高通滤波和谱降噪 |
| `goserver/wav.go` | 16-bit PCM WAV 写入 |
| `goserver/certs.go` | 自签证书生成与复用 |
| `goserver/setup.go` | 电脑端二维码和设备状态页 |
| `goserver/media_windows.go` | Windows 媒体键控制 |
| `web/app.js` | 手机端连接、播放、麦克风和 PWA 逻辑 |
| `web/worklet.js` | 播放环形缓冲和麦克风分帧 AudioWorklet |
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

仓库包含 `vendor/`，Go 1.24 默认使用 vendored 依赖，不需要联网下载模块。Opus 单元测试覆盖 PCM/Opus 双向往返、序列缺口 PLC、重复包、编码失败回退和旧 PCM 兼容。

手机端 JavaScript 语法检查：

```powershell
node --check web/app.js
node --check web/worklet.js
node --check web/sw.js
```

端到端测试脚本位于 `tools/`。它们需要 Python 环境和 `requirements.txt` 中的依赖：

```powershell
python -m pip install -r requirements.txt
python tools\verify_static.py
python tools\test_client.py --token <令牌>
python tools\test_speaker.py --token <令牌>
```

部分 Windows 音频和媒体键测试依赖本机设备、正常桌面会话及交互式权限，在 CI 或无音频设备的服务器上可能需要跳过。

## 已知限制

- 电脑端音频采集、虚拟声卡输出和媒体键目前只支持 Windows。
- 同一时间只允许一台手机连接。
- 手机浏览器必须通过 HTTPS 才能获得麦克风权限，首次需要接受自签证书。
- Opus 依赖浏览器 WebCodecs 的裸 Opus 支持；iOS Safari 或较旧浏览器不支持时会保持 PCM，不会影响基本功能。
- 当前 Opus 承载在 WebSocket/TCP 上，尚未实现 RTP/WebRTC 级 FEC、DTX、自适应码率和独立丢包恢复。
- PWA 的息屏播放和后台稳定性受手机系统影响，无法保证所有品牌一致。
- 浏览器无法可靠地在锁屏后持续采集麦克风。
- 降噪是轻量传统算法，不是神经网络模型；强噪声环境效果有限。
- 依赖局域网质量，Wi-Fi 抖动会造成延迟和欠载。
- 没有公网穿透、账号体系、多设备管理和企业级审计能力。

## 设计文档

- [`docs/需求与技术路线.md`](docs/需求与技术路线.md)：功能需求、音频参数、通信协议和线程模型。
- [`docs/方案设计.md`](docs/方案设计.md)：方案选型、系统架构、延迟预算和蓝牙对比。
- [`docs/Go重写与降噪.md`](docs/Go重写与降噪.md)：Go 版本结构和电脑端降噪实现。
- [`docs/Opus设计.md`](docs/Opus设计.md)：Opus 协商、帧格式、PLC、回退、性能和演进方案。
- [`docs/息屏播放说明.md`](docs/息屏播放说明.md)：PWA 锁屏播放和后台采集的能力边界。
- [`docs/APK方案评估.md`](docs/APK方案评估.md)：原生 Android 客户端的可行性和成本评估。

## 项目定位

PhoneBridge 是一个面向局域网自用场景的实时音频桥接工具，不是公网远程音频平台。公开部署或二次开发前，请根据实际网络环境补充访问控制、证书管理、日志脱敏和持续集成测试。

## 许可证

本项目采用 [MIT License](LICENSE)。
