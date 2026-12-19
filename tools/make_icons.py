"""生成 PWA 图标。

PWA 要求提供 192x192 和 512x512 的图标，maskable 图标用于 Android
自适应图标（系统会裁掉外圈约 20%），所以安全区要留够。

用法：
    python tools/make_icons.py
"""

from __future__ import annotations

from pathlib import Path

from PIL import Image, ImageDraw

ROOT = Path(__file__).resolve().parent.parent
ICON_DIR = ROOT / "web" / "icons"

BG = (11, 13, 18)
ACCENT = (91, 140, 255)
OK = (61, 220, 151)


def draw_speaker(size: int, inset: float) -> Image.Image:
    """画一个喇叭 + 声波的图标。

    inset 是四周留白的比例。maskable 图标要留大一些，因为系统会裁边。
    """
    img = Image.new("RGBA", (size, size), (0, 0, 0, 0))
    draw = ImageDraw.Draw(img)

    pad = int(size * inset)
    box = size - pad * 2

    # 底板
    draw.rounded_rectangle(
        [pad, pad, pad + box, pad + box],
        radius=int(box * 0.22),
        fill=BG,
    )

    cx = size // 2
    cy = size // 2
    unit = box / 100.0

    # 喇叭主体：左侧方块 + 右侧梯形
    body_w = 14 * unit
    body_h = 22 * unit
    left = cx - 26 * unit
    draw.rounded_rectangle(
        [left, cy - body_h / 2, left + body_w, cy + body_h / 2],
        radius=int(3 * unit),
        fill=ACCENT,
    )

    # 锥体起点往主体里收一点，避免拼接处出现缝隙
    overlap = 4 * unit
    cone = [
        (left + body_w - overlap, cy - body_h / 2),
        (left + body_w + 18 * unit, cy - 22 * unit),
        (left + body_w + 18 * unit, cy + 22 * unit),
        (left + body_w - overlap, cy + body_h / 2),
    ]
    draw.polygon(cone, fill=ACCENT)

    # 三道声波
    wave_x = left + body_w + 24 * unit
    for i, radius in enumerate((10, 18, 26)):
        r = radius * unit
        bbox = [wave_x - r, cy - r, wave_x + r, cy + r]
        draw.arc(bbox, start=-40, end=40, fill=OK, width=max(2, int(3.2 * unit)))

    return img


def main() -> None:
    ICON_DIR.mkdir(parents=True, exist_ok=True)

    # 普通图标：内容占 80%
    for size in (192, 512):
        draw_speaker(size, 0.10).save(ICON_DIR / f"icon-{size}.png")

    # maskable：内容缩到中间 60%，系统裁边后不会被切掉
    draw_speaker(512, 0.20).save(ICON_DIR / "icon-maskable-512.png")

    # iOS 的 apple-touch-icon 不做圆角，系统自己裁
    draw_speaker(180, 0.0).save(ICON_DIR / "apple-touch-icon.png")

    # 浏览器标签页图标
    draw_speaker(64, 0.06).save(ICON_DIR / "favicon.png")

    for path in sorted(ICON_DIR.glob("*.png")):
        with Image.open(path) as im:
            print(f"{path.name:<28} {im.size[0]}x{im.size[1]}  {path.stat().st_size} 字节")


if __name__ == "__main__":
    main()
