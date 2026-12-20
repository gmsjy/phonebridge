"""Check served frontend assets after a restart."""

import asyncio
import ssl

import aiohttp


async def main() -> None:
    context = ssl.create_default_context()
    context.check_hostname = False
    context.verify_mode = ssl.CERT_NONE
    connector = aiohttp.TCPConnector(ssl=context)
    async with aiohttp.ClientSession(connector=connector) as session:
        checks = (
            ("/", "mediaBtn"),
            ("/static/app.js", "media-control"),
            ("/party", "partyJoin"),
            ("/static/party.js", "party-state"),
            ("/static/party-worklet.js", "party-playback"),
        )
        for path, needle in checks:
            async with session.get(f"https://127.0.0.1:8443{path}") as response:
                text = await response.text()
                print(path, "status", response.status, needle, text.count(needle))


if __name__ == "__main__":
    asyncio.run(main())
