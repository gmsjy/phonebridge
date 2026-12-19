"""音频引擎：WASAPI 回环采集 + 手机麦克风音频落地。

线程模型
--------
* 采集线程：打开回环麦克风（抓电脑正在播放的声音），按固定帧长切成
  PCM 帧，交给回调推给 WebSocket。
* 播放线程（可选）：把手机麦克风的 PCM 写进虚拟声卡的输入端，让
  QQ/会议软件能把手机当成麦克风。检测到虚拟声卡时才启用。
* 录音线程（可选）：把手机麦克风的 PCM 落盘成 WAV，方便回放验证。

COM 注意事项：soundcard 会在首次访问设备时初始化 COM，采集和播放
放在不同线程里，各自持有自己的 COM 上下文，互不干扰。
"""

from __future__ import annotations

import logging
import queue
import threading
import time
import wave
from dataclasses import dataclass
from pathlib import Path
from typing import Callable

import numpy as np
import soundcard as sc

log = logging.getLogger("audio")

SAMPLE_RATE = 48000
SPEAKER_CHANNELS = 2
MIC_CHANNELS = 1
FRAME_MS = 20
FRAME_FRAMES = SAMPLE_RATE * FRAME_MS // 1000  # 960

# 虚拟声卡常见名字。注意方向：要让其他软件把手机当成麦克风，必须把音频
# 写进虚拟声卡的"播放端"（VB-Cable 叫 CABLE Input），其他软件再从它的
# "录音端"（CABLE Output）读走。
VIRTUAL_HINTS = ("cable input", "cable", "virtual", "vb-audio", "voicemeeter")


def _to_int16(data: np.ndarray) -> np.ndarray:
    """float32 [-1, 1] 转 int16，并防削波。"""
    return np.clip(data * 32767.0, -32768, 32767).astype(np.int16)


def _to_float32(data: np.ndarray) -> np.ndarray:
    """int16 转 float32 [-1, 1]。"""
    return (data.astype(np.float32) / 32768.0).astype(np.float32)


@dataclass
class AudioStats:
    frames_captured: int = 0
    frames_queued: int = 0
    frames_sent: int = 0
    frames_received: int = 0
    frames_written: int = 0
    underruns: int = 0
    dropped: int = 0


class SpeakerCapture:
    """抓取电脑的系统输出（WASAPI 回环），切成 PCM 帧。

    sink(frame_bytes) 在采集线程里被调用，frame_bytes 是
    960 帧 x 2 通道 x int16 = 3840 字节。
    """

    def __init__(self, sink: Callable[[bytes], None], device_name: str | None = None):
        self._sink = sink
        self._device_name = device_name
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None
        self.stats = AudioStats()
        self.error: str | None = None
        self.device_label = ""

    def start(self) -> None:
        self._stop.clear()
        self._thread = threading.Thread(target=self._run, name="speaker-capture", daemon=True)
        self._thread.start()

    def stop(self) -> None:
        self._stop.set()
        if self._thread and self._thread.is_alive():
            self._thread.join(timeout=3)

    def _resolve_device(self):
        if self._device_name:
            try:
                return sc.get_microphone(self._device_name, include_loopback=True)
            except Exception as exc:  # 设备名可能来自旧会话
                log.warning("指定的输出设备 %r 不可用：%s", self._device_name, exc)
        speaker = sc.default_speaker()
        # include_loopback=True 才能把输出端当成输入端抓
        return sc.get_microphone(speaker.name, include_loopback=True)

    def _run(self) -> None:
        try:
            mic = self._resolve_device()
            self.device_label = mic.name
            log.info("回环采集已启动：%s", mic.name)
            with mic.recorder(samplerate=SAMPLE_RATE, channels=SPEAKER_CHANNELS) as rec:
                while not self._stop.is_set():
                    data = rec.record(numframes=FRAME_FRAMES)
                    if data.shape[0] == 0:
                        continue
                    self.stats.frames_captured += data.shape[0]
                    try:
                        self._sink(_to_int16(data).tobytes())
                    except Exception as exc:
                        self.stats.dropped += 1
                        if self.stats.dropped % 50 == 1:
                            log.warning("推送音频帧失败：%s", exc)
        except Exception as exc:
            self.error = f"{type(exc).__name__}: {exc}"
            log.exception("回环采集异常退出")


def find_virtual_speaker() -> str | None:
    """找虚拟声卡的播放端名字（往里写音频），找不到返回 None。"""
    try:
        speakers = sc.all_speakers()
    except Exception:
        return None
    # 优先精确匹配 "Cable Input"
    for spk in speakers:
        if "cable input" in spk.name.lower():
            return spk.name
    for spk in speakers:
        low = spk.name.lower()
        if any(hint in low for hint in VIRTUAL_HINTS):
            return spk.name
    return None


class MicSink:
    """把手机麦克风的 PCM 落地到电脑。

    两个去向可以同时开：
    * record_dir 不为 None → 写 WAV 文件（始终可用）
    * virtual_mic 不为 None → 写进虚拟声卡输入端（需要装 VB-Cable）

    录音文件按需创建：只有真正收到第一帧手机麦克风数据时才落盘，
    避免服务启动或手机只连接不说话时产生空 WAV。
    """

    def __init__(
        self,
        record_dir: Path | None = None,
        virtual_speaker: str | None = None,
        max_queue: int = 200,
    ):
        self._record_dir = record_dir
        self._virtual_speaker = virtual_speaker
        self._queue: queue.Queue[bytes | None] = queue.Queue(maxsize=max_queue)
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None
        self._wav: wave.Wave_write | None = None
        self._wav_lock = threading.Lock()
        self.wav_path: Path | None = None
        self.stats = AudioStats()
        self.error: str | None = None
        self.sink_label = ""

    def start(self) -> None:
        self._stop.clear()
        if self._virtual_speaker:
            self.sink_label = f"虚拟声卡 {self._virtual_speaker}"
        elif self._record_dir is not None:
            self.sink_label = "录音文件（等待手机麦克风数据）"
        else:
            self.sink_label = "丢弃（未配置落点）"
        self._thread = threading.Thread(target=self._run, name="mic-sink", daemon=True)
        self._thread.start()

    def _open_wav(self) -> None:
        """收到第一帧麦克风数据后再创建文件。"""
        if self._record_dir is None or self.wav_path is not None:
            return
        try:
            self._record_dir.mkdir(parents=True, exist_ok=True)
            stamp = time.strftime("%Y%m%d-%H%M%S")
            path = self._record_dir / f"phone-mic-{stamp}.wav"
            suffix = 2
            while path.exists():
                path = self._record_dir / f"phone-mic-{stamp}-{suffix}.wav"
                suffix += 1
            wav = wave.open(str(path), "wb")
            wav.setnchannels(MIC_CHANNELS)
            wav.setsampwidth(2)
            wav.setframerate(SAMPLE_RATE)
        except Exception as exc:
            self.error = f"无法创建录音文件：{exc}"
            log.warning("%s（后续不再尝试录音）", self.error)
            self._record_dir = None
            return
        with self._wav_lock:
            self._wav = wav
            self.wav_path = path
        if "等待手机麦克风数据" in self.sink_label:
            self.sink_label = f"录音文件 {path.name}"
        log.info("手机麦克风录音文件：%s", path)

    def stop(self) -> None:
        self._stop.set()
        try:
            self._queue.put_nowait(None)
        except queue.Full:
            pass
        if self._thread and self._thread.is_alive():
            self._thread.join(timeout=3)
        with self._wav_lock:
            if self._wav is not None:
                try:
                    self._wav.close()
                except Exception:
                    pass
                self._wav = None

    def feed(self, pcm: bytes) -> None:
        """非阻塞投递。队列满时丢帧，保证实时性。"""
        if not pcm or len(pcm) % 2:
            self.stats.dropped += 1
            return
        if self._stop.is_set():
            self.stats.dropped += 1
            return
        if self._queue.full():
            self.stats.dropped += 1
            return
        self._open_wav()
        try:
            self._queue.put_nowait(pcm)
            self.stats.frames_received += 1
        except queue.Full:
            self.stats.dropped += 1

    def _run(self) -> None:
        player = None
        player_channels = 1
        if self._virtual_speaker:
            try:
                spk = sc.get_speaker(self._virtual_speaker)
                player_channels = max(1, int(getattr(spk, "channels", 1) or 1))
                player = spk.player(samplerate=SAMPLE_RATE, channels=player_channels)
                player.__enter__()
                log.info("手机麦克风已接入虚拟声卡播放端：%s", self._virtual_speaker)
            except Exception as exc:
                self.error = f"虚拟声卡不可用：{exc}"
                log.warning("%s（改为只录音）", self.error)
                player = None

        try:
            while True:
                try:
                    item = self._queue.get(timeout=0.2)
                except queue.Empty:
                    if self._stop.is_set():
                        break
                    continue
                if item is None:
                    break

                wrote = False
                with self._wav_lock:
                    if self._wav is not None:
                        try:
                            self._wav.writeframes(item)
                            wrote = True
                        except Exception as exc:
                            log.warning("写录音文件失败：%s", exc)

                if player is not None:
                    try:
                        samples = _to_float32(np.frombuffer(item, dtype=np.int16))
                        if player_channels > 1:
                            samples = np.repeat(samples[:, None], player_channels, axis=1)
                        player.play(samples)
                        wrote = True
                    except Exception as exc:
                        if not self.error:
                            self.error = f"写虚拟声卡失败：{exc}"
                            log.warning("%s（改为只录音）", self.error)
                        try:
                            player.__exit__(None, None, None)
                        except Exception:
                            pass
                        player = None

                if wrote:
                    self.stats.frames_written += 1
                else:
                    self.stats.dropped += 1
        finally:
            if player is not None:
                try:
                    player.__exit__(None, None, None)
                except Exception:
                    pass
