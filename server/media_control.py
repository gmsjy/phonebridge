"""Windows 全局媒体控制。"""

from __future__ import annotations

import ctypes
import platform


def toggle_play_pause() -> tuple[bool, str]:
    """发送全局媒体播放/暂停键；返回是否成功与说明。"""
    if platform.system() != "Windows":
        return False, "仅支持 Windows 电脑"

    try:
        user32 = ctypes.WinDLL("user32", use_last_error=True)
        user32.keybd_event.argtypes = (
            ctypes.c_ubyte,
            ctypes.c_ubyte,
            ctypes.c_ulong,
            ctypes.c_size_t,
        )
        user32.keybd_event.restype = None
        virtual_key = 0xB3  # VK_MEDIA_PLAY_PAUSE
        user32.keybd_event(virtual_key, 0, 0, 0)
        user32.keybd_event(virtual_key, 0, 2, 0)
        return True, "已发送播放/暂停键"
    except Exception as exc:
        return False, f"媒体控制失败：{exc}"
