"""端到端自测：模拟手机客户端连 WebSocket。

验证三件事：
1. 令牌校验（错误令牌必须被拒）
2. 能持续收到电脑声音的 PCM 帧（扬声器方向）
3. 上传的麦克风 PCM 被写进录音文件（麦克风方向）

用法：
    python tools/test_client.py --token <令牌> [--port 8443]
"""

from __future__ import annotations

import argparse
import asyncio
import json
import ssl
import wave
from pathlib import Path

import aiohttp
import numpy as np

ROOT = Path(__file__).resolve().parent.parent


async def run(token: str, port: int, seconds: float) -> int:
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    ctx.check_hostname = False
    ctx.verify_mode = ssl.CERT_NONE

    base = f"https://127.0.0.1:{port}"
    failures: list[str] = []

    async with aiohttp.ClientSession() as session:
        # ---- 1. 静态页与状态接口 ----
        async with session.get(f"{base}/", ssl=ctx) as resp:
            if resp.status != 200:
                failures.append(f"首页返回 {resp.status}")
            else:
                body = await resp.text()
                if "手机音响" not in body:
                    failures.append("首页内容异常")
                print(f"[1] 首页 OK ({len(body)} 字节)")

        for asset in ("/static/app.js", "/static/worklet.js"):
            async with session.get(base + asset, ssl=ctx) as resp:
                if resp.status != 200:
                    failures.append(f"{asset} 返回 {resp.status}")
                else:
                    print(f"[1] {asset} OK ({len(await resp.read())} 字节)")

        # ---- 2. 错误令牌必须被拒 ----
        try:
            bad = await session.ws_connect(f"{base}/ws?token=wrong-token", ssl=ctx)
            await bad.close()
            failures.append("错误令牌未被拒绝")
        except aiohttp.WSServerHandshakeError as err:
            if err.status == 403:
                print("[2] 错误令牌被拒绝 OK (403)")
            else:
                failures.append(f"错误令牌返回了 {err.status}，应为 403")

        # ---- 3. 正常连接 ----
        ws = await session.ws_connect(f"{base}/ws?token={token}", ssl=ctx, max_msg_size=0)
        cfg = json.loads((await ws.receive()).data)
        if cfg.get("type") != "config":
            failures.append(f"未收到配置：{cfg}")
            await ws.close()
            return 1
        sr = cfg["sampleRate"]
        ch = cfg["channels"]
        frame_frames = cfg["frameFrames"]
        mic_ch = cfg["micChannels"]
        print(f"[3] 配置 OK：{sr}Hz {ch}声道 {frame_frames}帧/包 麦克风{mic_ch}声道")

        # 按需启停：仅连 WebSocket 不应自动采集/录音，显式打开方向开关
        await asyncio.sleep(0.3)
        async with session.get(
            f"{base}/api/status", ssl=ctx, headers={"X-Bridge-Token": token}
        ) as resp:
            idle_status = await resp.json()
            if idle_status.get("speakerActive") or idle_status.get("micActive"):
                failures.append(f"未开启方向时采集已自动启动：{idle_status}")
            else:
                print("[3] 仅连接未启动采集 OK")

        await ws.send_json({"type": "speaker", "enabled": True})
        await ws.send_json({"type": "mic", "enabled": True})
        await ws.send_json({"type": "record", "enabled": True})
        await asyncio.sleep(0.5)

        # ---- 3b. 单连接互斥 ----
        try:
            second = await session.ws_connect(
                f"{base}/ws?token={token}", ssl=ctx, max_msg_size=0
            )
            await second.close()
            failures.append("第二个手机连接未被拒绝")
        except aiohttp.WSServerHandshakeError as err:
            if err.status == 409:
                print("[3] 第二个连接被拒绝 OK (409)")
            else:
                failures.append(f"第二个连接返回了 {err.status}，应为 409")

        # ---- 4. 收电脑声音 ----
        received = 0
        peak = 0.0
        bytes_expected = frame_frames * ch * 2

        async def receiver() -> None:
            nonlocal received, peak
            while True:
                msg = await ws.receive()
                if msg.type == aiohttp.WSMsgType.BINARY:
                    data = msg.data
                    if len(data) < 2 or data[0] != 0x01:
                        continue
                    if len(data) - 1 != bytes_expected:
                        failures.append(f"帧长异常：{len(data) - 1} != {bytes_expected}")
                        continue
                    pcm = np.frombuffer(data[1:], dtype=np.int16)
                    received += 1
                    peak = max(peak, float(np.max(np.abs(pcm))) / 32768.0)
                elif msg.type in (aiohttp.WSMsgType.CLOSE, aiohttp.WSMsgType.ERROR):
                    break

        recv_task = asyncio.create_task(receiver())

        # ---- 5. 发手机麦克风数据（440Hz 测试音） ----
        total_frames = int(sr * seconds)
        t = np.arange(total_frames) / sr
        tone = (0.3 * np.sin(2 * np.pi * 440 * t) * 32767).astype(np.int16)
        mic_bytes = frame_frames * mic_ch * 2
        sent = 0
        for start in range(0, total_frames - frame_frames, frame_frames):
            chunk = tone[start:start + frame_frames]
            if chunk.nbytes != mic_bytes:
                continue
            await ws.send_bytes(b"\x02" + chunk.tobytes())
            sent += 1
            await asyncio.sleep(0.02)

        await asyncio.sleep(0.5)
        recv_task.cancel()
        try:
            await recv_task
        except asyncio.CancelledError:
            pass

        print(f"[4] 收到电脑声音 {received} 帧，峰值 {peak:.4f}")
        print(f"[5] 已上传麦克风 {sent} 帧")

        # ---- 6. 状态接口（在连接内读取活动采集/落点统计） ----
        async with session.get(
            f"{base}/api/status", ssl=ctx, headers={"X-Bridge-Token": token}
        ) as resp:
            status = await resp.json()
            print(f"[6] 状态：{json.dumps(status, ensure_ascii=False)}")
            if not status.get("speakerActive") or not status.get("micActive"):
                failures.append(f"开启方向后状态未生效：{status}")
            if status.get("micFrames", 0) < sent:
                failures.append(
                    f"电脑端收到的麦克风帧数不足：{status.get('micFrames')} < {sent}"
                )
            if status.get("captureError"):
                failures.append(f"采集错误：{status['captureError']}")

        # 关闭麦克风方向后应立即停止落点与录音文件写入
        await ws.send_json({"type": "mic", "enabled": False})
        await ws.send_json({"type": "speaker", "enabled": False})
        await asyncio.sleep(0.4)
        async with session.get(
            f"{base}/api/status", ssl=ctx, headers={"X-Bridge-Token": token}
        ) as resp:
            stopped = await resp.json()
            if stopped.get("speakerActive") or stopped.get("micActive"):
                failures.append(f"关闭方向后仍在采集：{stopped}")
            else:
                print("[6] 关闭方向后采集与麦克风落点停止 OK")

        await ws.close()

    # ---- 7. 录音文件 ----
    rec = status.get("recordFile")
    if rec and Path(rec).exists():
        with wave.open(rec, "rb") as wav:
            n = wav.getnframes()
            rate = wav.getframerate()
            data = np.frombuffer(wav.readframes(n), dtype=np.int16)
            pk = float(np.max(np.abs(data))) / 32768.0 if data.size else 0.0
            print(f"[7] 录音文件 {Path(rec).name}：{n} 帧 @ {rate}Hz，峰值 {pk:.4f}")
            if pk < 0.05:
                failures.append("录音文件里没有检测到信号")
    else:
        failures.append(f"录音文件不存在：{rec}")

    if failures:
        print("\n失败项：")
        for f in failures:
            print("  [FAIL]", f)
        return 1

    print("\n全部通过")
    return 0


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--token", required=True)
    parser.add_argument("--port", type=int, default=8443)
    parser.add_argument("--seconds", type=float, default=3.0)
    args = parser.parse_args()
    raise SystemExit(asyncio.run(run(args.token, args.port, args.seconds)))


if __name__ == "__main__":
    main()
