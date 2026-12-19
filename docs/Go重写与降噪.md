# Go 电脑端与电脑端降噪

> 本文描述基础 PCM 链路和降噪实现。当前版本已在此之上增加可选 Opus 协商、序列号和 PLC，详见 [`Opus设计.md`](Opus设计.md)。

## 1. 范围

电脑端使用 Go 实现，手机端继续保持 PWA 和 WebSocket 协议不变：

- 48 kHz / 16-bit PCM，立体声电脑声音、单声道手机麦克风。
- 20 ms 分帧，令牌校验，单手机连接。
- WASAPI 回环采集、WAV 录音、可选写入 VB-Cable 播放端。
- HTTPS、二维码引导页、设备状态接口和媒体播放/暂停键。
- 手机麦克风在电脑端统一降噪，再送到 WAV 和虚拟声卡。

## 2. 代码结构

| 路径 | 作用 |
| --- | --- |
| `goserver/main.go` | 命令行参数、证书、令牌、HTTPS 服务生命周期 |
| `goserver/bridge.go` | HTTP 路由、WebSocket 协议、单连接、状态和音频队列 |
| `goserver/audio_windows.go` | WASAPI 回环采集、虚拟声卡回放、设备枚举 |
| `goserver/audio_stub.go` | 非 Windows 编译占位 |
| `goserver/denoise.go` | 纯 Go 流式高通 + 短时谱 Wiener 降噪 |
| `goserver/wav.go` | 48 kHz 单声道 16-bit WAV 写入 |
| `goserver/certs.go` | 带 SAN 的自签 HTTPS 证书 |
| `goserver/setup.go` | 二维码、电脑端设备状态页 |
| `goserver/media_windows.go` | Windows 全局媒体键控制 |
| `web/assets.go` | `go:embed` 嵌入手机端资源 |

## 3. 音频处理链路

### 3.1 电脑声音 → 手机

```text
系统默认或指定输出设备
  -> WASAPI 回环采集
  -> 20 ms 立体声 PCM
  -> 有界发送队列
  -> WebSocket 0x01 二进制帧
  -> 手机 AudioWorklet 环形缓冲
  -> 手机扬声器
```

发送队列有界。当手机网络短时阻塞时，优先丢弃旧帧而不是让延迟无限累加。

### 3.2 手机麦克风 → 电脑

```text
手机麦克风
  -> getUserMedia
  -> AudioWorklet 20 ms 单声道分帧
  -> WebSocket 0x02 二进制帧
  -> 电脑端降噪
  -> WAV 录音
  -> 虚拟声卡播放端（可选）
```

手机端关闭浏览器自带的回声消除、降噪和自动增益，避免浏览器语音处理破坏原始音频。统一降噪在电脑端完成。

## 4. 降噪算法

```text
手机麦克风 PCM
  -> 90 Hz 一阶高通（去除低频轰鸣）
  -> STFT（512 点 FFT，240 帧步进）
  -> 噪声谱估计（高平坦度或低能量帧才更新）
  -> 谱 Wiener 增益 + 频率/时间平滑
  -> 重叠相加
  -> WAV 录音 / CABLE Input
```

特点：

- 纯 Go、无 CGO，不增加运行时依赖。
- 输出长度与输入一致。
- 算法延迟约 10.7 ms，即 512 个 48 kHz 采样。
- 默认强度 `0.75`。
- `--denoise-strength` 调整强度，`--no-denoise` 关闭。
- 噪声学习只在“噪声样”帧更新，避免把稳定的持续音误判为噪声。
- 属于轻量传统语音增强，不等同于 RNNoise、DeepFilterNet 等神经网络降噪。

后续如果替换为神经网络模型，可以保持 `MicSink.Feed` 的输入输出接口不变，再接入 WASM、CGO 或独立 sidecar。

## 5. 媒体控制

手机发送：

```json
{"type":"media-control","action":"toggle"}
```

电脑端使用 Windows `SendInput` 发送 `VK_MEDIA_PLAY_PAUSE`：

- 使用扩展键标志。
- 同时发送按下和抬起事件。
- 返回明确的成功或失败消息。
- 需要运行在正常的交互式桌面会话中；Windows 服务或受限沙箱可能没有注入输入事件的权限。

## 6. 构建与运行

```powershell
.\tools\build-go.bat
.\tools\start-go.bat
```

构建产物是 `dist\phonebridge.exe`，网页资源已经嵌入，不需要 Python。

常用参数：

```text
--port 8443
--host 0.0.0.0
--speaker "设备名关键字"
--virtual "CABLE Input"
--no-virtual
--no-record
--no-denoise
--denoise-strength 0.75
--data-dir .
--token 固定令牌
--list-devices
```

不传 `--data-dir` 时，独立 exe 默认把 `certs/` 和 `recordings/` 放在 exe 所在目录；`tools\start-go.bat` 显式使用仓库根目录。

## 7. 系统依赖

- Windows 10 及以上。
- 首次或更换网络后，浏览器需要接受自签证书警告。
- 防火墙放行端口需要管理员权限。
- 要让会议或语音软件把手机当成麦克风，需要安装 VB-Cable 等虚拟声卡。
- 手机端息屏策略、Wi-Fi 抖动和 AudioWorklet 限制与电脑端语言无关。

## 8. 验证

```powershell
go test ./...
go vet ./...
```

测试覆盖：

- Windows `INPUT` 结构布局。
- 降噪后的帧长度、降噪效果和持续音保留。
- WAV 文件头写入。
- 证书生成与复用。
- 二维码和设备状态页渲染。
- 连接设备类型识别和状态字段。

媒体键的手动测试默认跳过，只有设置 `TEST_MEDIA=1` 且运行在正常交互式桌面会话时才会发送真实媒体键。
