"""临时验证媒体控制 WebSocket 协议。"""

import asyncio
import ssl
import sys

import aiohttp
from aiohttp import WSMsgType


async def main() -> None:
    token = sys.argv[1]
    ssl_context = ssl._create_unverified_context()
    url = f"https://127.0.0.1:8443/ws?token={token}"
    async with aiohttp.ClientSession() as session:
        async with session.ws_connect(url, ssl=ssl_context) as ws:
            print("CFG", await ws.receive_str())
            await ws.send_str('{"type":"media-control","action":"toggle"}')
            while True:
                message = await ws.receive()
                if message.type == WSMsgType.TEXT:
                    print("ACK", message.data)
                    if message.data.find('"ok": true') != -1:
                        break
                if message.type in (WSMsgType.CLOSE, WSMsgType.CLOSED, WSMsgType.ERROR):
                    raise RuntimeError("WebSocket closed before ack")


if __name__ == "__main__":
    asyncio.run(main())
