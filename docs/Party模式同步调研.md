# Party Mode 多设备同步与声道分离调研

## 1. 结论

原方案的方向正确，但需要做四个关键修正：

1. **把 Party Mode 和立体声分离拆成两个模式**：Party Mode 是所有设备播放同一份混音（通常为单声道），立体声分离是两台设备分别绑定左/右声道。
2. **浏览器不存在真正的 IP 组播**：多设备只能由服务端维护 N 个单播连接并扇出；2–6 台设备、每台 48 kbps 单声道在局域网内完全可行。
3. **Party Mode 不能用 WebRTC 原生 `<audio>`/NetEq 做严格的锚点同步**：需要应用层带时间戳的解码/PCM 数据，并在 AudioWorklet 中按时间调度；或使用 WebRTC DataChannel/Encoded Transform 获取带 PTS 的编码帧。
4. **时钟同步不能只测 offset**：可靠实现需要最小 RTT 样本、启动突发采样、漂移估计、单调时钟、代际/epoch 切换、硬件输出延迟补偿和慢速校正。

当前 PhoneBridge 是“单实例连接 + 单条下行”的结构，适合一对一的低延迟播放；多设备 Party Mode 需要设备注册表、每设备会话、媒体时间戳和独立播放调度，属于中等规模的架构升级，不是简单加一个广播循环。

## 2. 可参考的现有项目

| 项目/技术 | 现行做法 | 值得借鉴 | 局限 |
| --- | --- | --- | --- |
| BitChord / Listen Together | 服务端保存 `{positionMs, anchorMs, isPlaying}`；客户端测量服务器时钟偏移；每台设备按 `playhead = positionMs + max(0, serverNow - anchorMs)` 独立计算位置；启动前预留 lead time，周期重发状态 | 应用层锚点模型简单直接；不广播“现在播放”，而是广播“某位置在服务器某时刻成立” | 只解决应用层时钟，不能消除设备扬声器/耳机硬件延迟差异 |
| Snapcast | 每个音频块带服务器时间戳，客户端与服务器做 NTP 式时间同步，按时间戳和目标缓冲播放 | 时间戳随媒体帧走；持续时钟校准；可配置目标延迟 | 默认缓冲通常较大，偏向多房间稳定播放，不适合直接追求最低延迟；客户端是原生程序 |
| Sendspin | 时钟同步使用 NTP 式突发采样、最小 RTT 过滤、两状态 `[offset, drift]` Kalman 滤波；播放侧读取实际 sink 进度，使用软/硬同步阈值、插入静音或丢弃迟到帧 | **最值得借鉴**：估计漂移而不只是 offset；根据实际消费进度校正；区分渐近校正和硬重同步；主节点变化时 bump generation | 实现复杂度较高；浏览器端没有原生 sink 反馈接口，需要用 `AudioWorklet`、`getOutputTimestamp()` 和校准近似 |
| Ondaire | 保留最近 30 个时钟样本，取 5 个最小 RTT 样本的中位 offset；启动时 200 ms 内突发 10–20 次，之后 1 Hz；使用单调时钟；主节点变化时丢弃旧样本并重新同步 | 最小 RTT + 中位数过滤；启动快同步；单调时钟和 generation 设计 | 文档中的微秒/亚毫秒指标依赖专用硬件和校准，不能直接当作浏览器指标 |
| SoundMesh | 帧携带微秒时间戳，接收端自适应环形缓冲，起始目标 25/70/90 ms、最大 160 ms；积压超过 200 ms 丢弃旧帧；每订阅者有界队列 | 每个接收端独立有界缓冲，慢设备不拖慢采集和其他设备；时间戳与自适应水位结合 | 项目主要是 Android/Windows 原生，浏览器兼容性和浏览器音频路径不同 |
| Web Audio API | `AudioWorklet` 的 `currentFrame`/`currentTime` 可做样本级调度；`AudioContext.getOutputTimestamp()`、`outputLatency`、`baseLatency` 提供输出时间估计 | 适合做浏览器端精确排程和输出延迟补偿 | `outputLatency` 是估计值，蓝牙/系统音效可能不准确；仍需真机校准 |
| WebCodecs | 浏览器内解码 Opus/PCM，可保留每帧时间戳；Chrome 94+、Firefox 130+、Safari 26+ 支持，Firefox Android 仍有限 | 与 AudioWorklet 组合后可以完全控制播放时刻 | 老设备不保证支持；不支持时只能回退 PCM/WSS 或 WebRTC 媒体轨道 |
| WebRTC Encoded Transform | 可在发送/接收管线读写编码帧；Chrome 141+、Firefox 117+、Safari 15.4+，2025 年起成为 Baseline | 保留 RTP/ICE/DTLS 传输，同时拿到 Opus 帧和 RTP 时间戳，自己解码和调度 | 实现复杂，浏览器实现度仍不完全一致，需要重点验证 NACK/重传、时间戳和 Safari 行为 |
| WebTransport | HTTP/3 上的可靠流 + 不可靠数据报；Chrome 97+、Firefox 114+、Safari 26.4+，2026 年进入 Baseline | 可以作为未来“带时间戳数据报”的传输选项 | 需要 HTTP/3 服务端和证书配置；浏览器覆盖晚，不适合作为第一阶段唯一通道 |
| WebRTC DataChannel | `ordered:false`、`maxRetransmits:0` 可做不可靠乱序数据报；也可用部分可靠模式 | 复用现有 Pion PeerConnection；可传 Opus + 应用层 PTS，由 WebCodecs 解码、AudioWorklet 调度 | SCTP 仍有拥塞控制和缓冲行为，不等于裸 UDP；需要自行处理丢包、重复和迟到帧 |

## 3. 对原方案的逐项改进

### 3.1 模式拆分

- **Party Mode**：所有设备播放同一份内容。建议服务端先做 `(L+R)/2` 单声道混音，避免每台设备只听到半个节目。
- **立体声分离**：两台设备分别绑定左、右声道；适合固定摆位的双机立体声，不是通用多房间 Party Mode。
- **单机立体声**：保留现有 1:1 WebRTC 立体声模式，不强行降到单声道。

### 3.2 从“组播”改为“服务端扇出”

浏览器 WebRTC/WebSocket 都是单播，不能加入 IP 组播组。服务端为每个设备维护一个会话，发送时扇出：

```text
WASAPI 立体声 PCM
  -> 混音/声道拆分
  -> 每声道一次 Opus 编码（或 PCM 分帧）
  -> 设备 1..N 的单播连接
```

同一路单声道流可以在应用层编码一次再复制给多台设备。Pion 的 `TrackLocalStaticSample` 支持绑定多个 PeerConnection，但共享 track 的 NACK/RTX 行为需要实测；保守实现可以先每设备独立编码，CPU 成本仍然很低。

### 3.3 媒体时间线必须进入每一帧

仅下发 `{positionMs, anchorMs}` 不够。每帧媒体还需要一个服务端时间戳 `ptsMs`（或 64 位样本计数），客户端才能把“这一帧”放到正确的本地 AudioContext 时间：

```text
server media timeline: 0, 20, 40, 60 ... ms
frame: { seq, ptsMs, epoch, payload }
state: { epoch, playing, positionMs, anchorServerMs, leadMs }
```

直播采集没有播放器 position，`positionMs` 应基于服务端采集样本计数生成。采集重启、设备掉线或服务重启时递增 `epoch`，客户端丢弃旧 epoch 的帧和锚点。

### 3.4 时钟同步要增加漂移和过滤

建议采用以下组合，而不是单次 ping/pong：

1. 客户端启动时在 200 ms 内突发发送 10–20 次时钟请求，尽快获得同步样本。
2. 每个样本记录 `t0`（客户端发送）、`t2`（服务端接收）、`t3`（服务端发送）、`t4`（客户端接收），使用单调时钟。
3. `offset = ((t2 - t0) + (t3 - t4)) / 2`，`rtt = (t4 - t0) - (t3 - t2)`。
4. 保留最近 20–30 个样本，优先选择 RTT 最小的 5 个，再取中位数；RTT 异常大的样本直接丢弃。
5. 稳态每 1–5 秒继续采样，估计 offset 的缓慢漂移；不要在每次采样后跳变时钟，应用一个限速的平滑修正。
6. `AudioContext.currentTime` 和 `performance.now()` 是不同时间轴，必须明确转换；不要把 `Date.now()` 作为主时钟。
7. 状态变化（播放、暂停、重新开始、采集 epoch 变化）立即广播，周期心跳（2–5 秒）只负责新设备/休眠恢复。

### 3.5 播放调度放在 AudioWorklet

当前 `web/worklet.js` 的 `SpeakerProcessor` 是 FIFO 环形缓冲，只有 `BASE_TARGET_MS=40` 和 `MAX_TARGET_MS=100`，没有时间戳/锚点。Party Mode 需要改成时间线队列：

- 主线程把 `{ptsMs, epoch, pcm}` 或解码后的 PCM 发给 Worklet；
- Worklet 根据当前 `sampleRate`、`currentFrame`/`currentTime` 和 anchor 计算当前应播放的媒体时间；
- 帧早于播放头超过容忍值：丢弃，避免拖慢时间线；
- 播放头早于帧时间：输出静音等待；
- 每帧实际输出时间应接近 `anchor + lead + (ptsMs - positionMs) - outputLatency`；
- 不允许通过改变播放速率来“追赶”，除非明确接受变调/变速；优先用丢帧/补静音并保持采样率。

`AudioContext.getOutputTimestamp()` 可以作为把 AudioContext 时间映射到 `performance.now()` 的依据；`outputLatency` 只能作为初始补偿，不能替代真机校准。

### 3.6 WebRTC 多设备的设计选择

如果 Party Mode 继续用 WebRTC，有三条路径：

1. **原生媒体轨道 + NetEq**：实现最简单，保持现有 NACK/NetEq/PLC 优势；但浏览器没有“按服务器锚点绝对时间播放”的 API，严格 Party 同步只能做到尽力而为。
2. **WebRTC DataChannel + WebCodecs + AudioWorklet**：媒体帧带 PTS，应用层做时间线调度；可以配置不可靠乱序或部分可靠模式，但要自行处理丢包、重复、迟到和拥塞。
3. **WebRTC Encoded Transform + WebCodecs + AudioWorklet**：保留 RTP 传输，同时接管编码帧；能力最强但实现和兼容性风险最高。

建议先用 **WSS/WebCodecs/AudioWorklet** 做 Party Mode MVP，因为当前项目已经有 WSS Opus/WebCodecs 路径和 AudioWorklet；在局域网无丢包或低丢包下先验证同步模型。随后再比较 DataChannel/Encoded Transform，决定是否把 Party Mode 迁移到 WebRTC 传输。

### 3.7 硬件输出延迟和校准

- 浏览器只能提供 `baseLatency`/`outputLatency` 估计，无法知道真实扬声器到耳朵的时间。
- 不同手机、耳机、蓝牙音箱的差异可能超过网络时钟误差。
- 建议每台设备保存 `offsetMs`，提供“左右声道校准”或“节拍校准”页面；校准值只影响该设备的播放调度。
- Party Mode 的 lead time 建议可配置，初始可用 200–300 ms；需要稳定优先时可提高到 350 ms，但会明显增加端到端延迟。

### 3.8 多设备连接和麦克风策略

- 当前 `Bridge` 只有单个 `ws`、`rtc`、连接槽和音频会话，必须增加 `deviceId` 注册表；每个设备只允许一个逻辑会话，重连替换旧会话。
- 每个设备的状态、声道角色、时钟样本、缓冲水位和最后心跳独立保存。
- 下行每设备有界队列；慢设备只丢自己的旧帧，不能阻塞采集或其他设备。
- 多台手机同时上传麦克风会产生串音、回声和混音复杂度。第一阶段建议 Party Mode 只做下行；若需要麦克风，明确“一个活动麦克风”或只允许指定设备说话。

## 4. 推荐的分阶段路线

### Phase A：同步模型 PoC

- 2–3 台设备，单声道混音，WSS/WebCodecs + AudioWorklet；
- 增加媒体 `ptsMs`、`epoch`、`party-state`、时钟 ping/pong；
- 目标先不追求“亚毫秒”，先验证 10 分钟内漂移、暂停/恢复、重连后重新对齐；
- 记录设备间相对播放位置误差、端到端延迟、欠载和丢帧。

### Phase B：声道绑定

- 设备注册 `deviceId` 与 `channel`（mono/left/right）；
- 服务端拆 L/R 或生成 mono mix；
- 增加设备级 `offsetMs` 校准和左右声道摆位提示；
- 对比“两台手机 L/R”与“单台手机立体声”的差异。

### Phase C：传输层比较

- WSS/WebCodecs 与 WebRTC DataChannel（不可靠乱序/部分可靠）做 A/B；
- 有需要再评估 WebRTC Encoded Transform；
- 比较 0%、1%、3%、5% 丢包下的同步误差、P95 延迟、NACK/重传和 CPU。

### Phase D：产品化

- 设备管理页面、最大设备数限制、断线重连、状态监控；
- 麦克风策略、Party Mode UI、校准流程；
- 真实 Android/iOS、Wi-Fi 和 USB 网络共享测试。

## 5. 需要重点验证的指标

- 设备间相对播放误差：P50 / P95 / 最大，分别记录网络同步误差和声学误差；
- 10–30 分钟时钟漂移和校正次数；
- 端到端延迟：采集、编码、网络、解码、AudioWorklet 排队、硬件输出；
- 丢包/乱序下 NACK、PLC、丢帧和重新对齐时间；
- 单设备卡顿是否影响其他设备；
- 浏览器差异：Chrome/Edge Android、Safari iOS 26+、Firefox；
- 蓝牙/耳机/扬声器路径的输出延迟和校准需求。

## 6. 当前落地实现（MVP）

本轮已经在不修改原 `/ws` 单机链路的前提下，落地独立 `/party` 模式：

| 模块 | 实现 |
| --- | --- |
| 服务端 | `goserver/party.go`：设备注册表、最多 4 台设备、同一 `deviceId` 重连替换、声道混音/拆分、每设备有界队列、慢设备隔离 |
| 时间线 | 服务端单调毫秒时钟；`party-state` 每 2 秒广播；暂停/继续时立即广播；继续播放递增 `epoch` |
| 时钟同步 | `clock-ping` / `clock-pong`；客户端启动突发采样，之后每 2 秒采样；保留低 RTT 样本并取 offset 中位数 |
| 媒体帧 | 二进制 WSS 帧，头长 28 字节：`PBR1`、`epoch`、`seq`、`ptsMs`、采样率、声道编号、编码编号、保留位；载荷为 raw Opus 包或 48 kHz 16-bit little-endian 单声道 PCM |
| 编解码 | 连接携带 `codec=opus|pcm`；WebCodecs 可用时每声道以 64 kbit/s 编码一次并共享给同声道设备；解码或编码失败立即回退 PCM |
| 浏览器调度 | `web/party-sync.js` 计算时钟样本、RTT 过滤和时间线；`web/party.js` 用 WebCodecs 解码 Opus；`web/party-worklet.js` 按 `currentFrame` 绝对位置写入 PCM，缺帧保持静音，不改变播放速率 |
| 页面 | `web/party.html`：设备 ID、mono/left/right、RTT、offset、缓冲、在线设备列表、本机延迟补偿（按设备 ID 保存在本机浏览器）、电脑本机暂停/继续；电脑端 `/setup` 同步展示 Party 在线设备、声道、编码和丢帧 |
| 安全 | `/party` 页面无音频数据；WebSocket 握手必须带配对令牌；暂停/继续只允许来自电脑回环地址 |

服务端不会为所有设备维护同一个发送队列。采集回调按声道生成帧后，逐个写入设备的非阻塞队列；队列满时只丢弃该设备的旧帧。同一设备 ID 的新连接会替换旧连接，但旧连接的迟到清理不会删除新会话。

当前 MVP 已经完成 WSS/WebCodecs/AudioWorklet 路径的 Opus 压缩：每个活跃声道每 20 ms 只编码一次，同声道设备复用同一个 payload；WebCodecs 不可用、配置失败或运行时解码失败时回退到单声道 PCM。Opus 目标码率为 64 kbit/s，另加 28 字节帧头和 WebSocket/TLS 开销；PCM 回退约 768 kbit/s/设备。WebRTC DataChannel、Encoded Transform、FEC 和 PLC 仍属于下一阶段。

### 6.1 自动化模拟覆盖

Go 协议测试覆盖：

- 真实 WebSocket 握手、令牌拒绝、状态广播和二进制扇出；
- `mono=(L+R)/2`、left/right 精确分流；
- 同一帧在所有设备上保持相同 `epoch/seq/ptsMs`；
- 同声道多台 Opus 设备收到完全相同的编码 payload，并可解码为 960 帧/20 ms；
- 同声道分别有 Opus 和 PCM 设备时，两端共享同一帧元数据，Opus 设备收到可解码的 Opus 包，PCM 设备收到同声道原始 PCM；
- Opus 输入异常时只把受影响设备切到 PCM，后续帧继续传输；
- 同一 `deviceId` 替换、4 台上限、慢设备不阻塞其他设备；
- 采集在首台设备加入时启动、最后一台离开时停止；
- 暂停冻结播放头、继续递增 `epoch` 并重新建立 lead。

JavaScript 纯逻辑和 Worklet 测试覆盖：

- NTP 式 offset/RTT 公式和低 RTT 中位数过滤；
- 不同客户端 `performance.now()` 原点、不同 RTT、不同时钟偏移下，映射到同一个服务器播放时刻；
- 应用层缺帧时保留时间线上的静音间隔，而不是把后续音频前移；
- 旧 `epoch`、迟到帧、暂停状态帧丢弃；
- 大漂移/休眠恢复后重新锚定，并清空 Worklet 旧队列；
- 48 kHz 精确块调度，以及非 48 kHz 输出时的线性重采样回退。

本机真实浏览器冒烟测试使用 Edge + Playwright 的两个隔离上下文，直接连接实际 HTTPS Go 服务，结果为：

- 两个上下文分别以 `left`、`right` 加入同一个 Party，并协商为 `opus/opus`；
- `/api/status` 返回两台设备，声道为 `left/right`；
- `AudioWorklet` 启动成功，时钟样本完成收敛（本次本机 RTT 显示约 `0.5 ms`）；
- 服务端持续发送 20 ms Opus 帧，两个页面都完成 WebCodecs 解码并把 PCM 帧排入各自时间线；
- 使用 `--codec pcm` 重启服务后，两个页面协商为 `pcm/pcm`，直接 PCM 帧也成功进入调度；
- 电脑本机页面发送暂停/继续后，两个页面均收到状态变化；
- 两个页面均无 JavaScript `pageerror` 或 console error；
- 服务端实际启动了本机 WASAPI 回环采集。

Headless Edge 没有真实声卡输出，因此浏览器测试验证的是“协商、Opus 解码/回退、时间线排程”，不声称验证了最终扬声器渲染；Worklet 的样本级调度由独立测试验证。该测试也不包含真实手机、Wi-Fi 丢包或声学输出延迟。

### 6.2 120 秒网络场景模拟

使用 `tools/simulate_party.cjs`，固定种子，模拟 3 台设备、20 ms 帧、300 ms lead，设备上下行延迟分别取不同组合（包含非对称链路），共 6000 帧。结果如下：

| 应用层缺帧率 | 成功调度帧数 | 最大连续静音间隔 | 最坏时钟/对齐偏差 | 迟到帧 |
| --- | --- | --- | --- | --- |
| 0% | 6000 / 6000 | 0 ms | 13.35 ms | 0 |
| 1% | 5932–5951 | 40 ms | 13.35 ms | 0 |
| 5% | 5702–5711 | 60 ms | 13.35 ms | 0 |
| 10% | 5366–5424 | 100 ms | 13.35 ms | 0 |

这里的“偏差”包含模拟链路上下行不对称导致的 NTP 估算法向误差；它说明时钟估算法只能降低误差，不能消除硬件和非对称路径误差。`lead=300 ms` 在本次模拟中吸收了设定范围内的抖动，但真实设备还必须通过页面上的本机延迟补偿校准扬声器/耳机路径。

**边界说明：** WSS 基于 TCP，物理丢包通常表现为重传和队头阻塞，而不是直接少一个应用帧；服务端慢设备队列溢出会产生应用层缺帧，但真实 Wi-Fi 严重丢包还可能造成整条连接停顿。上述结果验证的是时间线在缺帧、抖动和时钟偏移下的行为，不等价于真实手机、真实声学输出或 WebRTC/UDP 真机测试。当前环境没有 Android/iOS 真机、ADB 或 USB 网络共享设备，因此没有声称完成真机多设备声学同步测试。

### 6.3 运行模拟

```powershell
node tools/test_party_sync.cjs
node tools/test_party_worklet.cjs
node tools/simulate_party.cjs
go test ./goserver -run TestParty -count=1
```

实际 HTTPS 服务启动后，可执行双浏览器冒烟测试（本机环境需要 Playwright 与 Edge/Chrome）：

```powershell
python tools/test_party_browser.py --base-url https://127.0.0.1:18443 --token <令牌> --require-opus
```

服务端使用 `--codec pcm` 启动时，将末尾参数改为 `--require-pcm`，可验证整条 PCM 回退链路。

下一步的真机验收应至少记录：两台手机的相对声学误差 P50/P95、30 分钟漂移、蓝牙/扬声器/耳机硬件延迟差异、WSS 重传造成的欠载，以及 USB 网络共享和 2.4/5 GHz Wi-Fi 的对比。

## 7. 参考

- [BitChord / Listen Together 后端说明](https://github.com/hehewhy321-afk/openchord/blob/main/backend/README.md)
- [Snapcast 二进制协议](https://github.com/badaix/snapcast/blob/develop/doc/binary_protocol.md)
- [Sendspin 播放同步设计](https://github.com/Sendspin/sendspin-cpp/blob/main/docs/playback-sync.md)
- [Ondaire 时钟同步设计](https://github.com/rmalchow/ondaire/blob/main/docs/architecture/clock-sync.md)
- [SoundMesh 架构与协议](https://github.com/like-an-old-dog/SoundMesh/blob/main/docs/ARCHITECTURE.md)
- [web.dev：Synchronize audio and video playback on the web](https://web.dev/audio-output-latency)
- [MDN：AudioContext.getOutputTimestamp](https://developer.mozilla.org/en-US/docs/Web/API/AudioContext/getOutputTimestamp)
- [MDN：AudioContext.outputLatency](https://developer.mozilla.org/en-US/docs/Web/API/AudioContext/outputLatency)
- [Can I Use：WebRTC Encoded Transform](https://caniuse.com/wf-webrtc-encoded-transform)
- [Can I Use：WebCodecs](https://caniuse.com/webcodecs)
- [Can I Use：WebTransport](https://caniuse.com/webtransport)
