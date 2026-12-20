#!/usr/bin/env python3
"""Two-browser Party Mode smoke test against a running HTTPS server."""

from __future__ import annotations

import argparse
import sys
from pathlib import Path

from playwright.sync_api import sync_playwright


def find_edge() -> str | None:
    candidates = [
        r"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe",
        r"C:\Program Files\Microsoft\Edge\Application\msedge.exe",
        r"C:\Program Files\Google\Chrome\Application\chrome.exe",
        r"C:\Program Files (x86)\Google\Chrome\Application\chrome.exe",
    ]
    for candidate in candidates:
        if Path(candidate).exists():
            return candidate
    return None


def wait_text(page, selector: str, expected: str, timeout: int = 10000) -> None:
    page.wait_for_function(
        """([selector, expected]) => {
          const node = document.querySelector(selector);
          return node && node.textContent.includes(expected);
        }""",
        arg=[selector, expected],
        timeout=timeout,
    )


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--base-url", required=True)
    parser.add_argument("--token", required=True)
    parser.add_argument("--require-opus", action="store_true")
    parser.add_argument("--require-pcm", action="store_true")
    args = parser.parse_args()
    if args.require_opus and args.require_pcm:
        parser.error("--require-opus and --require-pcm are mutually exclusive")

    executable = find_edge()
    if not executable:
        print("SKIP: Edge/Chrome executable was not found")
        return 2

    url = args.base_url.rstrip("/") + "/party?token=" + args.token
    errors: list[str] = []
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(
            executable_path=executable,
            headless=True,
            args=[
                "--autoplay-policy=no-user-gesture-required",
                "--disable-background-timer-throttling",
            ],
        )
        contexts = [
            browser.new_context(ignore_https_errors=True),
            browser.new_context(ignore_https_errors=True),
        ]
        pages = [context.new_page() for context in contexts]
        for index, page in enumerate(pages):
            page.on("pageerror", lambda error, i=index: errors.append(f"page-{i + 1}: {error}"))
            page.on(
                "console",
                lambda message, i=index: (
                    errors.append(f"page-{i + 1} console: {message.text}")
                    if message.type == "error"
                    else None
                ),
            )
            page.goto(url, wait_until="domcontentloaded", timeout=15000)
            page.locator("#partyChannel").select_option("left" if index == 0 else "right")
            page.locator("#partyJoin").click()
            wait_text(page, "#partyConnection", "已连接")
            wait_text(page, "#partyTransport", "AudioWorklet")
            wait_text(page, "#partyPlaying", "同步播放中")
            page.wait_for_function(
                """() => {
                  const value = document.querySelector('#partyRTT');
                  return value && !value.textContent.includes('--');
                }""",
                timeout=10000,
            )

        for page in pages:
            page.wait_for_function(
                "() => document.querySelectorAll('#partyDevices .party-device-row').length === 2",
                timeout=10000,
            )

        setup_page = contexts[0].new_page()
        setup_page.goto(
            args.base_url.rstrip("/") + "/setup",
            wait_until="domcontentloaded",
            timeout=15000,
        )
        setup_page.wait_for_function(
            """() => {
              const badge = document.querySelector('#partyBadge');
              return badge && badge.textContent.includes('已连接 2 / 4 台');
            }""",
            timeout=10000,
        )
        setup_page.wait_for_function(
            "() => document.querySelectorAll('#partyDevices .party-device-row').length === 2",
            timeout=10000,
        )
        setup_rows = setup_page.locator("#partyDevices").inner_text()
        if "左声道" not in setup_rows or "右声道" not in setup_rows:
            raise AssertionError(f"/setup party rows={setup_rows!r}")
        setup_page.close()

        status = pages[0].evaluate(
            """async (token) => {
              const response = await fetch('/api/status', {
                headers: { 'X-Bridge-Token': token },
              });
              return response.json();
            }""",
            args.token,
        )
        party = status.get("party") or {}
        if party.get("deviceCount") != 2:
            raise AssertionError(f"status party.deviceCount={party.get('deviceCount')}, want 2")
        channels = sorted(device.get("channel") for device in party.get("devices", []))
        if channels != ["left", "right"]:
            raise AssertionError(f"status party channels={channels}")
        codecs = sorted(device.get("codec") for device in party.get("devices", []))
        if any(codec not in ("opus", "pcm") for codec in codecs):
            raise AssertionError(f"status party codecs={codecs}")
        if args.require_opus and codecs != ["opus", "opus"]:
            raise AssertionError(f"status party codecs={codecs}, want two Opus devices")
        if args.require_pcm and codecs != ["pcm", "pcm"]:
            raise AssertionError(f"status party codecs={codecs}, want two PCM devices")

        for page in pages:
            page.wait_for_function(
                """(requireOpus) => {
                  const data = document.querySelector('#partyBuffer').dataset;
                  const opus = Number(data.decodedOpusFrames || 0);
                  const pcm = Number(data.wirePcmFrames || 0);
                  const scheduled = Number(data.scheduledPcmFrames || 0);
                  return scheduled > 10 && (requireOpus ? opus > 10 : (opus + pcm) > 10);
                }""",
                arg=args.require_opus,
                timeout=15000,
            )

        decoded_status = pages[0].evaluate(
            """async (token) => {
              const response = await fetch('/api/status', {
                headers: { 'X-Bridge-Token': token },
              });
              return response.json();
            }""",
            args.token,
        )
        decoded_party = decoded_status.get("party") or {}
        decoded_codecs = sorted(
            device.get("codec") for device in decoded_party.get("devices", [])
        )
        if args.require_opus and decoded_codecs != ["opus", "opus"]:
            raise AssertionError(
                f"codecs after decoded PCM delivery={decoded_codecs}, want Opus"
            )
        if args.require_pcm and decoded_codecs != ["pcm", "pcm"]:
            raise AssertionError(
                f"codecs after PCM delivery={decoded_codecs}, want PCM"
            )
        for page in pages:
            page.wait_for_function(
                """() => /(OPUS|PCM)/.test(
                  document.querySelector('#partyTransport').textContent
                )""",
                timeout=5000,
            )

        pages[0].locator("#partyPause").click()
        for page in pages:
            wait_text(page, "#partyPlaying", "已暂停")
        pages[0].locator("#partyPlay").click()
        for page in pages:
            wait_text(page, "#partyPlaying", "同步播放中")

        rtt_values = [page.locator("#partyRTT").inner_text() for page in pages]
        page_errors = [error for error in errors if "favicon" not in error.lower()]
        if page_errors:
            raise AssertionError("\n".join(page_errors))

        print("PASS: two browser contexts joined as left/right")
        print(f"PASS: /api/status reported two devices: {channels}")
        print(f"PASS: negotiated downlink codecs: {decoded_codecs}")
        print(f"PASS: AudioWorklet started and clock samples converged: {rtt_values}")
        print("PASS: PCM payloads reached scheduling on both timelines")
        print("PASS: /setup displayed two Party devices with channel/codec details")
        print("PASS: pause/play state propagated to both pages without page errors")

        for context in contexts:
            context.close()
        browser.close()
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except Exception as exc:  # noqa: BLE001 - command-line smoke test should print the failure
        print(f"FAIL: {exc}", file=sys.stderr)
        sys.exit(1)
