"""扬声器方向自测：电脑放测试音，同时用客户端收 WebSocket 帧。

验证"电脑的声音真的能被手机端收到"，而不只是链路连通。

用法：
    python tools/test_speaker.py --token <令牌> [--port 8443]
"""

from __future__ import annotations

import argparse
import asyncio
import json
import ssl
import threading
import time

import aiohttp
import numpy as np
import soundcard as sc

SAMPLE_RATE = 48000


def play_tone(seconds: float) -> None:
    """在电脑默认输出上放一段 440Hz 测试音。"""
    spk = sc.default_speaker()
    t = np.arange(int(SAMPLE_RATE * seconds)) / SAMPLE_RATE
    tone = 0.4 * np.sin(2 * np.pi * 440 * t)
    stereo = np.stack([tone, tone], axis=1).astype("float32")
    spk.play(stereo, samplerate=SAMPLE_RATE)


async def run(token: str, port: int, seconds: float) -> int:
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    ctx.check_hostname = False
    ctx.verify_mode = ssl.CERT_NONE

    failures: list[str] = []
    received = 0
    peak = 0.0
    chunks: list[np.ndarray] = []

    async with aiohttp.ClientSession() as session:
        ws = await session.ws_connect(
            f"https://127.0.0.1:{port}/ws?token={token}", ssl=ctx, max_msg_size=0
        )
        cfg = json.loads((await ws.receive()).data)
        ch = cfg["channels"]
        expected = cfg["frameFrames"] * ch * 2

        await ws.send_json({"type": "speaker", "enabled": True})
        # 先等采集稳定，再开始放音
        await asyncio.sleep(0.5)

        player = threading.Thread(target=play_tone, args=(seconds,), daemon=True)
        player.start()

        deadline = time.time() + seconds + 1.5
        while time.time() < deadline:
            try:
                msg = await asyncio.wait_for(ws.receive(), timeout=1.0)
            except asyncio.TimeoutError:
                continue
            if msg.type != aiohttp.WSMsgType.BINARY:
                continue
            data = msg.data
            if len(data) < 2 or data[0] != 0x01:
                continue
            if len(data) - 1 != expected:
                failures.append(f"帧长异常：{len(data) - 1} != {expected}")
                continue
            pcm = np.frombuffer(data[1:], dtype=np.int16)
            received += 1
            peak = max(peak, float(np.max(np.abs(pcm))) / 32768.0)
            chunks.append(pcm)

        await ws.close()

    print(f"收到 {received} 帧，峰值 {peak:.4f}")

    if received == 0:
        failures.append("没有收到任何音频帧")
    if peak < 0.05:
        failures.append("收到的音频里没有信号（电脑可能没在放声音，或回环没抓到）")
    else:
        # 校验主频是不是 440Hz，确认传的是真音频而不是噪声
        if chunks:
            mono = np.concatenate(chunks).astype(np.float64)
            if ch > 1:
                mono = mono.reshape(-1, ch).mean(axis=1)
            spec = np.abs(np.fft.rfft(mono * np.hanning(len(mono))))
            freqs = np.fft.rfftfreq(len(mono), 1 / SAMPLE_RATE)
            dominant = float(freqs[int(np.argmax(spec))])
            print(f"主频 {dominant:.1f} Hz")
            if abs(dominant - 440) > 25:
                failures.append(f"主频应为 440Hz，实际 {dominant:.1f}Hz")

    if failures:
        print("\n失败项：")
        for f in failures:
            print("  [FAIL]", f)
        return 1

    print("\n扬声器方向通过：电脑声音已成功传到手机端")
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
