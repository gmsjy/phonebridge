"""手机当电脑的扬声器和麦克风 — PC 端服务。

职责
----
1. 起一个 HTTPS 静态服务，把 web/ 目录发给手机浏览器。
2. 起一个 WebSocket，把电脑的系统声音（WASAPI 回环）推给手机，
   同时把手机麦克风的 PCM 收下来落到电脑。
3. 用配对 token 校验连接，拒绝同网段其他设备接入。

用法
----
    python server/pc_server.py                 # 默认端口 8443
    python server/pc_server.py --port 9443
    python server/pc_server.py --no-record     # 不录手机麦克风
    python server/pc_server.py --list-devices  # 看可用设备
"""

from __future__ import annotations
import argparse
import asyncio
import base64
import io
import json
import logging
import secrets
import ssl
import sys
from contextlib import suppress
from pathlib import Path

from aiohttp import WSMsgType, web

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "server"))

import audio as audio_mod  # noqa: E402
from certs import ensure_cert, lan_ip  # noqa: E402
from media_control import toggle_play_pause  # noqa: E402
from setup_page import render_setup_page  # noqa: E402

log = logging.getLogger("bridge")

WEB_DIR = ROOT / "web"
RECORD_DIR = ROOT / "recordings"
TOKEN_FILE = ROOT / "certs" / "token"
MIC_FRAME_BYTES = audio_mod.FRAME_FRAMES * audio_mod.MIC_CHANNELS * 2


class Bridge:
    """持有音频引擎和当前连接状态。"""

    def __init__(self, token: str, record: bool, speaker: str | None, virtual: str | None):
        self.token = token
        self.speaker_name = speaker
        self.capture: audio_mod.SpeakerCapture | None = None
        self.mic_sink: audio_mod.MicSink | None = None
        self.last_capture: audio_mod.SpeakerCapture | None = None
        self.last_mic_sink: audio_mod.MicSink | None = None
        self.ws: web.WebSocketResponse | None = None
        self.ws_lock = asyncio.Lock()
        self._loop: asyncio.AbstractEventLoop | None = None
        self._queue: asyncio.Queue[bytes] = asyncio.Queue(maxsize=64)
        self._pump_task: asyncio.Task | None = None
        self.record = record
        self.virtual = virtual
        self.connected_from = ""

    # ---------- 音频 → 网络 ----------

    def _on_frame(self, pcm: bytes) -> None:
        """采集线程回调：把帧丢进 asyncio 队列。线程安全。"""
        loop = self._loop
        if loop is None:
            return

        def _put():
            capture = self.capture
            if self._queue.full():
                try:
                    self._queue.get_nowait()  # 丢最旧的，保实时
                    if capture is not None:
                        capture.stats.dropped += 1
                except asyncio.QueueEmpty:
                    pass
            try:
                self._queue.put_nowait(pcm)
                if capture is not None:
                    capture.stats.frames_queued += 1
            except asyncio.QueueFull:
                if capture is not None:
                    capture.stats.dropped += 1

        loop.call_soon_threadsafe(_put)

    async def _pump(self) -> None:
        """从队列取帧，编码成二进制消息发给手机。"""
        while True:
            pcm = await self._queue.get()
            ws = self.ws
            if ws is None or ws.closed:
                continue
            try:
                # 协议：1 字节类型 + 数据。类型 0x01 = 电脑声音
                await ws.send_bytes(b"\x01" + pcm)
                if self.capture is not None:
                    self.capture.stats.frames_sent += 1
            except Exception as exc:
                log.warning("发送音频失败：%s", exc)
                if self.capture is not None:
                    self.capture.stats.dropped += 1

    # ---------- 生命周期 ----------

    def start_audio(self) -> None:
        if self.capture is not None:
            return
        self._loop = asyncio.get_running_loop()
        self.capture = audio_mod.SpeakerCapture(self._on_frame, self.speaker_name)
        self.capture.start()
        self.mic_sink = audio_mod.MicSink(
            record_dir=RECORD_DIR if self.record else None,
            virtual_speaker=self.virtual,
        )
        self.mic_sink.start()
        self._pump_task = asyncio.create_task(self._pump())

    async def stop_audio(self) -> None:
        task = self._pump_task
        self._pump_task = None
        if task is not None:
            task.cancel()
            with suppress(asyncio.CancelledError):
                await task

        capture, sink = self.capture, self.mic_sink
        self.last_capture = capture or self.last_capture
        self.last_mic_sink = sink or self.last_mic_sink
        self.capture = None
        self.mic_sink = None
        if capture is not None:
            await asyncio.to_thread(capture.stop)
        if sink is not None:
            await asyncio.to_thread(sink.stop)

    def status(self) -> dict:
        cap = self.capture or self.last_capture
        sink = self.mic_sink or self.last_mic_sink
        return {
            "connected": bool(self.ws and not self.ws.closed),
            "audioRunning": self.capture is not None,
            "client": self.connected_from,
            "sampleRate": audio_mod.SAMPLE_RATE,
            "channels": audio_mod.SPEAKER_CHANNELS,
            "frameFrames": audio_mod.FRAME_FRAMES,
            "micChannels": audio_mod.MIC_CHANNELS,
            "captureDevice": cap.device_label if cap else "",
            "captureError": cap.error if cap else None,
            "micSink": sink.sink_label if sink else "",
            "micSinkError": sink.error if sink else None,
            "recordFile": str(sink.wav_path) if sink and sink.wav_path else None,
            "virtualSpeaker": self.virtual,
            "capturedFrames": cap.stats.frames_captured if cap else 0,
            "queuedFrames": cap.stats.frames_queued if cap else 0,
            "sentFrames": cap.stats.frames_sent if cap else 0,
            "droppedFrames": cap.stats.dropped if cap else 0,
            "micFrames": sink.stats.frames_received if sink else 0,
            "micWritten": sink.stats.frames_written if sink else 0,
        }


# ---------- HTTP 路由 ----------


def _is_loopback(request: web.Request) -> bool:
    remote = request.remote or ""
    return (
        remote in ("127.0.0.1", "::1", "localhost")
        or remote.startswith("127.")
        or remote.startswith("::ffff:127.")
    )


def _token_ok(request: web.Request, bridge: Bridge) -> bool:
    token = request.headers.get("X-Bridge-Token") or request.query.get("token", "")
    return secrets.compare_digest(token, bridge.token)


def load_or_create_token(explicit: str | None) -> str:
    """默认令牌持久化到 certs/token，避免服务重启后已安装 PWA 失效。"""
    if explicit:
        return explicit
    try:
        token = TOKEN_FILE.read_text(encoding="ascii").strip()
        if len(token) >= 16:
            return token
    except OSError:
        pass

    token = secrets.token_urlsafe(16)
    try:
        TOKEN_FILE.parent.mkdir(parents=True, exist_ok=True)
        TOKEN_FILE.write_text(token + "\n", encoding="ascii")
    except OSError as exc:
        log.warning("无法保存令牌：%s（本次仍可使用）", exc)
    return token


async def index(request: web.Request) -> web.FileResponse:
    return web.FileResponse(WEB_DIR / "index.html")


async def setup_page(request: web.Request) -> web.Response:
    """电脑端打开此页，用手机扫描页面上的二维码。"""
    if not _is_loopback(request):
        return web.Response(status=403, text="setup is available only on the PC")
    bridge: Bridge = request.app["bridge"]
    token = request.query.get("token") or bridge.token
    ip = request.query.get("host") or lan_ip()
    port = request.query.get("port") or str(request.app["port"])
    url = f"https://{ip}:{port}/?token={token}"

    import qrcode

    qr = qrcode.QRCode(
        version=None,
        error_correction=qrcode.constants.ERROR_CORRECT_H,
        box_size=10,
        border=2,
    )
    qr.add_data(url)
    qr.make(fit=True)
    image = qr.make_image(fill_color="#0b0d12", back_color="white")

    buffer = io.BytesIO()
    image.save(buffer, format="PNG")
    qr_data_uri = "data:image/png;base64," + base64.b64encode(buffer.getvalue()).decode()

    html = render_setup_page(url=url, token=token, qr_data_uri=qr_data_uri)
    return web.Response(text=html, content_type="text/html", charset="utf-8")


async def sw_js(request: web.Request) -> web.FileResponse:
    """Service Worker 必须从根路径提供。

    浏览器规定 SW 的脚本路径决定了它能控制的最大作用域：注册在
    /static/sw.js 就只能控制 /static/ 下的页面，拿不到根作用域。
    所以这里单独挂一个 /sw.js 路由，指向 web/ 里的同一个文件。
    """
    return web.FileResponse(
        WEB_DIR / "sw.js",
        headers={
            "Cache-Control": "no-cache",
            "Service-Worker-Allowed": "/",
        },
    )


async def manifest_json(request: web.Request) -> web.FileResponse:
    """manifest 用正确的 MIME 提供，避免部分浏览器拒绝解析。"""
    return web.FileResponse(
        WEB_DIR / "manifest.json",
        headers={"Content-Type": "application/manifest+json"},
    )


async def status_api(request: web.Request) -> web.Response:
    bridge: Bridge = request.app["bridge"]
    if not _token_ok(request, bridge):
        return web.Response(status=403, text="forbidden: bad token")
    return web.json_response(bridge.status())


async def ws_handler(request: web.Request) -> web.StreamResponse:
    bridge: Bridge = request.app["bridge"]
    if not _token_ok(request, bridge):
        log.warning("令牌无效，拒绝连接：%s", request.remote)
        # 握手阶段就拒绝：返回普通 HTTP 响应，客户端拿到 403
        return web.Response(status=403, text="forbidden: bad token")

    ws = web.WebSocketResponse(max_msg_size=max(4096, MIC_FRAME_BYTES + 1), heartbeat=20)
    try:
        async with bridge.ws_lock:
            if bridge.ws is not None and not bridge.ws.closed:
                log.warning("已有手机连接，拒绝新连接：%s", request.remote)
                return web.Response(status=409, text="conflict: another phone is connected")
            await ws.prepare(request)
            bridge.ws = ws
            bridge.connected_from = request.remote or "unknown"
            bridge.start_audio()
            log.info("手机已连接：%s", bridge.connected_from)

        # 先下发配置，手机据此设置 AudioContext
        cfg = {
            "type": "config",
            "sampleRate": audio_mod.SAMPLE_RATE,
            "channels": audio_mod.SPEAKER_CHANNELS,
            "frameFrames": audio_mod.FRAME_FRAMES,
            "micChannels": audio_mod.MIC_CHANNELS,
        }
        await ws.send_str(json.dumps(cfg))

        async for msg in ws:
            if msg.type == WSMsgType.BINARY:
                data = msg.data
                if len(data) < 2:
                    continue
                kind = data[0]
                if kind == 0x02 and bridge.mic_sink:  # 手机麦克风
                    payload = bytes(data[1:])
                    if len(payload) != MIC_FRAME_BYTES:
                        log.warning("丢弃异常麦克风帧：%s 字节", len(payload))
                        continue
                    bridge.mic_sink.feed(payload)
            elif msg.type == WSMsgType.TEXT:
                try:
                    payload = json.loads(msg.data)
                except json.JSONDecodeError:
                    continue
                if payload.get("type") == "ping":
                    await ws.send_str(json.dumps({"type": "pong", "t": payload.get("t")}))
                elif payload.get("type") == "media-control" and payload.get("action") == "toggle":
                    ack = {
                        "type": "media-control",
                        "action": "toggle",
                        "ok": False,
                        "message": "媒体控制执行中",
                    }
                    await ws.send_str(json.dumps(ack))
                    ok, message = toggle_play_pause()
                    await ws.send_str(
                        json.dumps(
                            {
                                "type": "media-control",
                                "action": "toggle",
                                "ok": ok,
                                "message": message,
                            }
                        )
                    )
            elif msg.type in (WSMsgType.CLOSE, WSMsgType.ERROR):
                break
    finally:
        async with bridge.ws_lock:
            if bridge.ws is ws:
                bridge.ws = None
                bridge.connected_from = ""
                await bridge.stop_audio()
        log.info("手机已断开")

    return ws


# ---------- 启动 ----------


def build_app(bridge: Bridge, port: int = 8443) -> web.Application:
    app = web.Application()
    app["bridge"] = bridge
    app["port"] = port
    app.router.add_get("/", index)
    app.router.add_get("/setup", setup_page)
    app.router.add_get("/sw.js", sw_js)
    app.router.add_get("/manifest.json", manifest_json)
    app.router.add_get("/api/status", status_api)
    app.router.add_get("/ws", ws_handler)
    app.router.add_static("/static/", WEB_DIR)
    return app


def list_devices() -> None:
    import soundcard as sc

    print("输出设备（电脑声音从这里来）：")
    for spk in sc.all_speakers():
        print(f"  - {spk.name}  ({spk.channels} 声道)")
    print("\n输入设备：")
    for mic in sc.all_microphones():
        print(f"  - {mic.name}  ({mic.channels} 声道)")
    virtual = audio_mod.find_virtual_speaker()
    print(f"\n虚拟声卡播放端：{virtual or '未检测到（手机麦克风只能录音，不能被其他软件识别）'}")


def main() -> None:
    parser = argparse.ArgumentParser(description="手机当电脑的扬声器和麦克风")
    parser.add_argument("--port", type=int, default=8443)
    parser.add_argument("--host", default="0.0.0.0")
    parser.add_argument("--speaker", default=None, help="指定抓哪个输出设备，默认用系统默认输出")
    parser.add_argument("--virtual", default=None, help="指定虚拟声卡播放端，默认自动检测")
    parser.add_argument("--no-virtual", action="store_true", help="禁用虚拟声卡自动检测")
    parser.add_argument("--no-record", action="store_true", help="不把手机麦克风录成文件")
    parser.add_argument("--list-devices", action="store_true")
    parser.add_argument(
        "--token",
        default=None,
        help="固定令牌；默认使用 certs/token 中持久化的随机令牌",
    )
    args = parser.parse_args()

    logging.basicConfig(
        level=logging.INFO,
        format="%(asctime)s [%(levelname)s] %(message)s",
        datefmt="%H:%M:%S",
    )

    if args.list_devices:
        list_devices()
        return

    ip = lan_ip()
    cert_path, key_path = ensure_cert(ROOT / "certs", ip)
    token = load_or_create_token(args.token)

    virtual = None if args.no_virtual else (args.virtual or audio_mod.find_virtual_speaker())
    bridge = Bridge(
        token=token,
        record=not args.no_record,
        speaker=args.speaker,
        virtual=virtual,
    )

    ssl_ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    ssl_ctx.load_cert_chain(str(cert_path), str(key_path))

    url = f"https://{ip}:{args.port}/?token={token}"

    print("=" * 62)
    print("  手机当电脑的扬声器和麦克风")
    print("=" * 62)
    print("  电脑浏览器打开下面的二维码页面，用手机扫码：")
    print(f"    https://localhost:{args.port}/setup")
    print()
    print("  或直接把下面地址发给手机（需与电脑同一 Wi-Fi）：")
    print(f"    {url}")
    print()
    print(f"  本机测试： https://localhost:{args.port}/?token={token}")
    print(f"  令牌：     {token}")
    print(f"  虚拟声卡： {virtual or '未检测到 → 手机麦克风只录音'}")
    print(f"  录音目录： {RECORD_DIR if not args.no_record else '已关闭'}")
    print()
    print("  首次访问会提示证书不受信任，点『高级 → 继续前往』即可。")
    print("  按 Ctrl+C 停止。")
    print("=" * 62)

    try:
        import qrcode

        qr = qrcode.QRCode(border=1)
        qr.add_data(url)
        qr.make(fit=True)
        qr.print_ascii(invert=True)
        print()
    except Exception:
        pass

    app = build_app(bridge, port=args.port)

    async def on_cleanup(app: web.Application) -> None:
        await bridge.stop_audio()

    app.on_cleanup.append(on_cleanup)

    web.run_app(app, host=args.host, port=args.port, ssl_context=ssl_ctx, print=None)


if __name__ == "__main__":
    main()
