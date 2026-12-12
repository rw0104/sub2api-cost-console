"""Chromium companion to TestAntigravityNativeBrowserE2E, using an isolated Go fixture."""
import json
import os
from pathlib import Path
import re
import socket
import subprocess
import sys
import time
from urllib.parse import urlparse
from urllib.request import urlopen

from playwright.sync_api import expect, sync_playwright


def exercise(page, origin, fixture):
    def route_request(route):
        url = urlparse(route.request.url)
        if url.hostname != "127.0.0.1" or url.netloc != urlparse(origin).netloc:
            route.abort()
        elif re.search(r"/admin/accounts/(?:\d+/usage|usage/batch)(?:/|$)", url.path):
            # Passive dashboard polling is outside this test's verification
            # transport. Only the explicit Verify action can contact a peer.
            route.fulfill(status=200, json={"code": 0, "data": {}})
        else:
            route.continue_()

    def post(suffix, button):
        with page.expect_response(lambda r: urlparse(r.url).path.endswith(suffix)
                                  and r.request.method == "POST") as result:
            button.click()
        response = result.value
        assert response.status == 200, f"{suffix} returned {response.status}"
        return response.json()["data"]

    def snapshot(stage):
        text = page.locator("body").inner_text()
        assert fixture["initial"] not in text
        assert "SYNTHETIC_ROTATED_" not in text and "SYNTHETIC_ACCESS_" not in text
        assert "synthetic-native-google-id" not in text
        out = os.environ.get("SUB2API_ANTIGRAVITY_BROWSER_EVIDENCE")
        if out:
            dest = Path(out)
            dest.mkdir(parents=True, exist_ok=True)
            page.screenshot(path=str(dest / f"{stage}.png"))

    page.route("**/*", route_request)
    page.add_init_script("localStorage.setItem('sub2api_locale', 'en')")
    page.set_default_timeout(30000)
    expect.set_options(timeout=30000)
    page.goto(origin + "/login", wait_until="domcontentloaded", timeout=90000)
    page.locator("#email").fill(fixture["email"], timeout=90000)
    page.locator("#password").fill(fixture["password"])
    page.get_by_role("button", name="Sign In", exact=True).click()
    page.wait_for_url(re.compile(r"/(dashboard|admin/)"))
    page.goto(origin + "/admin/accounts", wait_until="domcontentloaded", timeout=90000)
    more = page.get_by_role("button", name="More Actions", exact=True)
    expect(more).to_be_visible(timeout=90000)
    welcome = page.locator("#driver-popover-content")
    expect(welcome).to_be_visible(timeout=15000)
    welcome.get_by_role("button", name="Close", exact=True).click()
    expect(welcome).to_be_hidden()
    more.click()
    page.get_by_role("button", name="Import", exact=True).click()
    dialog = page.get_by_role("dialog").filter(has_text="Antigravity-Manager")
    dialog.get_by_role("radio", name="Antigravity-Manager").check()
    dialog.locator("#antigravity-manager-file").set_input_files({
        "name": "synthetic.json", "mimeType": "application/json",
        "buffer": json.dumps([{"email": fixture["source"], "refresh_token": fixture["initial"]}]).encode(),
    })
    dialog.locator(f'input[type="checkbox"][value="{fixture["group"]}"]').check()
    preview = post("/antigravity-manager/preview", dialog.get_by_role("button", name="Check and preview"))
    assert [row["state"] for row in preview["rows"]] == ["candidate"]
    snapshot("01-preview")
    result = post("/antigravity-manager/confirm", dialog.get_by_role("button", name=re.compile(r"^Confirm 1 account")))
    assert result["created"] == 1
    expect(dialog.get_by_text("Import result", exact=True)).to_be_visible()
    print("imported", flush=True)
    assert sys.stdin.readline().strip() == "ready"
    dialog.get_by_text("Verify and manage this account", exact=True).click()
    verified = post("/antigravity/verify", dialog.get_by_role("button", name="Verify with Google"))
    assert verified["state"] == "verified_ready" and not verified["schedulable"]
    activate = dialog.get_by_role("button", name="Activate account", exact=True)
    expect(activate).to_be_enabled()
    snapshot("02-ready")
    active = post("/antigravity/activate", activate)
    assert active["state"] == "active_verified" and active["schedulable"]
    expect(dialog.get_by_text("Verified and active", exact=True)).to_be_visible()
    snapshot("03-active")
    dialog.get_by_role("button", name="Close modal").click()
    expect(dialog).to_have_count(0)
    expect(page.get_by_text(fixture["source"], exact=True).first).to_be_visible()


def main():
    fixture = json.loads(sys.stdin.readline())
    backend = urlparse(fixture["backend"])
    assert backend.scheme == "http" and backend.hostname == "127.0.0.1" and backend.port
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    origin = f"http://127.0.0.1:{port}"
    root = Path(__file__).resolve().parents[1]
    env = {**os.environ, "VITE_DEV_PROXY_TARGET": fixture["backend"], "VITE_DEV_PORT": str(port)}
    vite = subprocess.Popen(["node", "node_modules/vite/bin/vite.js", "--host", "127.0.0.1",
                             "--port", str(port), "--strictPort"], cwd=root, env=env,
                            stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        for _ in range(120):
            if vite.poll() is not None:
                raise RuntimeError("Vite fixture exited before startup")
            try:
                with urlopen(origin, timeout=2) as response:
                    if response.status == 200:
                        break
            except OSError:
                time.sleep(0.25)
        else:
            raise RuntimeError("Vite fixture did not become ready")
        with sync_playwright() as playwright:
            browser = playwright.chromium.launch()
            try:
                page = browser.new_page(viewport={"width": 1440, "height": 1080}, locale="en-US")
                try:
                    exercise(page, origin, fixture)
                except Exception:
                    evidence = os.environ.get("SUB2API_ANTIGRAVITY_BROWSER_EVIDENCE")
                    if evidence and not page.is_closed():
                        dest = Path(evidence)
                        dest.mkdir(parents=True, exist_ok=True)
                        page.screenshot(path=str(dest / "failure.png"), mask=[page.locator("#password")])
                    raise
            finally:
                browser.close()
    finally:
        vite.terminate()
        vite.wait(timeout=10)


if __name__ == "__main__":
    main()
