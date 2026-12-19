"""电脑端二维码引导页 HTML。"""

from __future__ import annotations

import html


def render_setup_page(*, url: str, token: str, qr_data_uri: str) -> str:
    safe_url = html.escape(url, quote=True)
    safe_token = html.escape(token, quote=True)

    return f"""<!DOCTYPE html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>扫码连接手机音响</title>
  <style>
    * {{ box-sizing: border-box; }}
    body {{
      margin: 0;
      min-height: 100vh;
      display: flex;
      align-items: center;
      justify-content: center;
      background: #0b0d12;
      color: #e8ecf4;
      font: 15px/1.6 -apple-system, "PingFang SC", "Microsoft YaHei", system-ui, sans-serif;
    }}
    main {{
      width: min(92vw, 560px);
      padding: 28px;
      background: #151923;
      border: 1px solid #252b3a;
      border-radius: 18px;
      text-align: center;
    }}
    h1 {{ margin: 0 0 6px; font-size: 24px; }}
    .sub {{ color: #8b94a8; margin-bottom: 20px; }}
    .qr {{
      display: inline-block;
      padding: 14px;
      background: #fff;
      border-radius: 12px;
    }}
    .qr img {{ display: block; width: min(60vw, 280px); height: auto; }}
    .url {{
      margin: 18px 0 8px;
      padding: 12px;
      background: #1f2432;
      border-radius: 10px;
      font-size: 13px;
      word-break: break-all;
      user-select: all;
    }}
    button {{
      width: 100%;
      padding: 12px;
      border: 0;
      border-radius: 10px;
      background: #5b8cff;
      color: #fff;
      font-size: 15px;
      font-weight: 600;
      cursor: pointer;
    }}
    .hint {{ color: #8b94a8; font-size: 13px; margin-top: 16px; text-align: left; }}
    .token {{ font-family: ui-monospace, Consolas, monospace; }}
  </style>
</head>
<body>
  <main>
    <h1>扫码连接手机音响</h1>
    <div class="sub">手机与电脑需在同一个 Wi-Fi / 局域网</div>
    <div class="qr">
      <img src="{qr_data_uri}" alt="手机扫码连接二维码">
    </div>
    <div class="url" id="url">{safe_url}</div>
    <button id="copyBtn">复制网址</button>
    <div class="hint">
      <p>1. 用手机相机或浏览器扫二维码。</p>
      <p>2. 首次打开如提示证书不受信任，点 <b>高级 → 继续前往</b>。</p>
      <p>3. 用完整地址打开一次后，可点页面里的“安装到主屏幕”，以后自动连接。</p>
      <p>4. 本次令牌：<span class="token">{safe_token}</span></p>
    </div>
  </main>
  <script>
    document.getElementById('copyBtn').addEventListener('click', async () => {{
      const text = document.getElementById('url').textContent.trim();
      try {{
        await navigator.clipboard.writeText(text);
        document.getElementById('copyBtn').textContent = '已复制';
      }} catch (e) {{
        document.getElementById('copyBtn').textContent = '请手动复制上方网址';
      }}
    }});
  </script>
</body>
</html>
"""
