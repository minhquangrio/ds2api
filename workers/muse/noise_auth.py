"""Cookie-based Muse.ai session bootstrap over curl_cffi without Chromium."""

from __future__ import annotations

import html as html_lib
import json
import re
import uuid
from dataclasses import dataclass, replace
from typing import Any
from urllib.parse import urlencode, urlparse, urlsplit

from curl_cffi.curl import CurlError
from curl_cffi.requests import AsyncSession as BrowserAsyncSession
from curl_cffi.requests.exceptions import ProxyError as CurlProxyError

from .browser_session import DriverFailure

MUSE_BASE = "https://muse.ai"
DEFAULT_ACCEPT_LANGUAGE = "vi-VN,vi;q=0.9,en-US;q=0.8,en;q=0.7"


@dataclass(slots=True)
class MuseBootstrap:
    """Resolved Hatch VM metadata and admission tokens from Muse bootstrap."""

    gateway_url: str
    vm_name: str
    admission: str
    notary: str | None = None
    locale: str = "en-US"
    session_status: str = "unknown"
    vm_state: str | None = None

    @property
    def vm_id(self) -> str:
        if self.vm_name:
            return self.vm_name
        host = urlparse(self.gateway_url).hostname or ""
        return host.split(".", 1)[0]

    def websocket_url(self) -> str:
        params = {
            "vm_id": self.vm_id,
            "auth_" + "token": self.admission,
            "app_id": "hatch-web",
            "request_id": str(uuid.uuid4()),
        }
        if self.notary:
            params["notary_" + "token"] = self.notary
        return "wss://hatch.metaaivm.com/v1/noise?" + urlencode(params)


def validate_proxy(raw: str | None) -> str | None:
    """Validate an account proxy URL and return normalized string or None."""
    text = (raw or "").strip()
    if not text:
        return None
    parsed = urlsplit(text)
    if parsed.scheme not in {"http", "https", "socks5", "socks5h"} or not parsed.hostname or not parsed.port:
        raise DriverFailure("invalid account proxy configuration", "proxy_error", 502)
    # Upgrade socks5:// -> socks5h:// so libcurl/python-socks resolve hostnames
    # on the proxy side and avoid VPS IPv6 AAAA addresses rejected by IPv4 SOCKS5 proxies.
    if parsed.scheme == "socks5":
        return "socks5h://" + text[len("socks5://"):]
    return text


def parse_noise_cookies(raw: str) -> list[dict[str, str]]:
    """Parse cookie header, JSON object/list, or Netscape cookie file text."""
    text = str(raw or "").strip()
    entries: dict[tuple[str, str], dict[str, str]] = {}

    def put(name: str, value: str, domain: str = ".muse.ai", path: str = "/") -> None:
        clean_name = name.strip()
        if not clean_name:
            return
        clean_domain = "muse.ai" if clean_name.startswith("__Host-") else ((domain or ".muse.ai").strip() or ".muse.ai")
        clean_path = "/" if clean_name.startswith("__Host-") else ((path or "/").strip() or "/")
        entries[(clean_name, clean_domain)] = {
            "name": clean_name,
            "value": str(value).strip(),
            "domain": clean_domain,
            "path": clean_path,
        }

    if text.startswith("[") or text.startswith("{"):
        try:
            parsed = json.loads(text)
            if isinstance(parsed, list):
                for item in parsed:
                    if isinstance(item, dict) and item.get("name") and item.get("value") is not None:
                        put(
                            str(item["name"]),
                            str(item["value"]),
                            str(item.get("domain") or ".muse.ai"),
                            str(item.get("path") or "/"),
                        )
            elif isinstance(parsed, dict):
                for k, v in parsed.items():
                    if k and v is not None:
                        put(str(k), str(v))
        except Exception:
            pass

    if not entries and ("\t" in text or text.startswith("# Netscape")):
        for line in text.splitlines():
            stripped = line.strip()
            if not stripped or stripped.startswith("#"):
                continue
            parts = stripped.split("\t")
            if len(parts) >= 7:
                put(parts[5], parts[6], parts[0], parts[2])

    if not entries:
        for item in text.split(";"):
            name, sep, value = item.strip().partition("=")
            if sep and name.strip() and value.strip():
                put(name, value)

    if not any(item["name"] == "hatch_sess" and item["value"] for item in entries.values()):
        raise DriverFailure("hatch_sess session cookie is required", "missing_credentials", 401)
    return list(entries.values())


class MuseSessionAuth:
    """Authenticates and bootstraps Hatch VM admission over HTTP without Chromium."""

    def __init__(self, cookies_raw: str, proxy: str | None = None, timeout: float = 30.0) -> None:
        self.cookies_list = parse_noise_cookies(cookies_raw)
        self.proxy = validate_proxy(proxy)
        proxies = {"http": self.proxy, "https": self.proxy} if self.proxy else None
        self.browser = BrowserAsyncSession(
            impersonate="chrome",
            timeout=timeout,
            proxies=proxies,
            headers={"Accept-Language": DEFAULT_ACCEPT_LANGUAGE},
        )
        for item in self.cookies_list:
            self.browser.cookies.set(
                item["name"], item["value"], domain=item["domain"], path=item["path"]
            )

    def cookie_header(self) -> str:
        """Return merged `name=value` cookie string for credential persistence."""
        seen: dict[str, str] = {}
        for cookie in self.browser.cookies.jar:
            if cookie.name:
                seen[cookie.name] = cookie.value
        return "; ".join(f"{k}={v}" for k, v in seen.items())

    @staticmethod
    def _api_headers(referer: str = MUSE_BASE + "/") -> dict[str, str]:
        return {
            "Accept": "*/*",
            "Origin": MUSE_BASE,
            "Referer": referer,
            "Sec-Fetch-Site": "same-origin",
            "Sec-Fetch-Mode": "cors",
            "Sec-Fetch-Dest": "empty",
        }

    @staticmethod
    def _find_string(text: str, field: str, required: bool = True) -> str | None:
        bs = chr(92)
        normalized = html_lib.unescape(text).replace(bs + '"', '"').replace(bs + "/", "/")
        match = re.search(rf'"{re.escape(field)}"\s*:\s*"([^"\\]*(?:\\.[^"\\]*)*)"', normalized)
        if not match:
            if required:
                raise DriverFailure(f"Muse bootstrap field {field!r} not found", "session_expired", 401)
            return None
        raw = match.group(1)
        try:
            return json.loads('"' + raw + '"')
        except Exception:
            return raw

    async def _request(self, method: str, url: str, **kwargs):
        try:
            return await self.browser.request(method, url, **kwargs)
        except CurlProxyError as exc:
            raise DriverFailure(f"Muse proxy connection failed: {exc}", "proxy_error", 502) from exc
        except CurlError as exc:
            raise DriverFailure(f"Muse HTTP transport failed: {exc}", "upstream_error", 502) from exc

    async def auth_check(self) -> dict[str, Any]:
        resp = await self._request(
            "POST",
            MUSE_BASE + "/api/auth/check",
            headers=self._api_headers(MUSE_BASE + "/thread/new"),
        )
        if resp.status_code == 401:
            raise DriverFailure("Muse session expired or rejected", "session_expired", 401)
        if resp.status_code == 429:
            raise DriverFailure("Muse account rate limited", "rate_limit_exceeded", 429)
        if resp.status_code >= 400:
            raise DriverFailure(f"Muse auth check returned HTTP {resp.status_code}", "upstream_error", 502)
        try:
            data = resp.json()
        except ValueError as exc:
            raise DriverFailure("Muse auth check returned non-JSON response", "upstream_error", 502) from exc
        if data.get("ok") is False:
            raise DriverFailure("Muse session expired or rejected", "session_expired", 401)
        return data

    async def session_state(self) -> dict[str, Any]:
        resp = await self._request("GET", MUSE_BASE + "/api/session", headers=self._api_headers())
        if resp.status_code == 401:
            raise DriverFailure("Muse session expired or rejected", "session_expired", 401)
        if resp.status_code == 429:
            raise DriverFailure("Muse account rate limited", "rate_limit_exceeded", 429)
        if resp.status_code != 200:
            raise DriverFailure(f"Muse session check returned HTTP {resp.status_code}", "upstream_error", 502)
        data = resp.json()
        return data if isinstance(data, dict) else {}

    async def bootstrap_page(self) -> MuseBootstrap:
        resp = await self._request(
            "GET",
            MUSE_BASE + "/",
            headers={"Accept": "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"},
            allow_redirects=True,
        )
        if resp.status_code == 401:
            raise DriverFailure("Muse session expired or rejected", "session_expired", 401)
        if resp.status_code == 429:
            raise DriverFailure("Muse account rate limited", "rate_limit_exceeded", 429)
        if resp.status_code >= 400:
            raise DriverFailure(f"Muse bootstrap page failed: HTTP {resp.status_code}", "upstream_error", 502)
        if "login" in str(resp.url).lower():
            raise DriverFailure("Muse session redirected to login", "session_expired", 401)
        text = resp.text
        return MuseBootstrap(
            gateway_url=self._find_string(text, "gateway" + "Url") or "",
            vm_name=self._find_string(text, "vm" + "Name") or "",
            admission=self._find_string(text, "auth" + "Token") or "",
            notary=self._find_string(text, "notary" + "Token", required=False),
            locale=(self._find_string(text, "viewer" + "Locale", required=False) or "en-US").replace("_", "-"),
        )

    async def wake_vm(self, bootstrap: MuseBootstrap, retry_count: int = 0) -> dict[str, Any]:
        resp = await self._request(
            "POST",
            MUSE_BASE + "/api/hatch/vm/wake",
            json={
                "vm_id": bootstrap.vm_id,
                "retry_count": retry_count,
                "connect_attempt_id": str(uuid.uuid4()),
            },
            headers=self._api_headers(),
        )
        if resp.status_code == 401:
            raise DriverFailure("Muse session expired or rejected", "session_expired", 401)
        if resp.status_code == 429:
            raise DriverFailure("Muse account rate limited", "rate_limit_exceeded", 429)
        if resp.status_code >= 400:
            raise DriverFailure(f"Muse VM wake failed: HTTP {resp.status_code}", "vm_unavailable", 503)
        return resp.json()

    async def refresh_hatch_token(self, bootstrap: MuseBootstrap) -> MuseBootstrap:
        resp = await self._request(
            "POST",
            MUSE_BASE + "/api/hatch/token",
            json={"vmAddress": bootstrap.gateway_url, "vmName": bootstrap.vm_name},
            headers=self._api_headers(),
        )
        if resp.status_code == 401:
            raise DriverFailure("Muse session expired or rejected", "session_expired", 401)
        if resp.status_code >= 400:
            raise DriverFailure(f"Muse Hatch token request failed: HTTP {resp.status_code}", "vm_unavailable", 503)
        data = resp.json()
        admission = data.get("token") or bootstrap.admission
        notary = data.get("notary_" + "token") or bootstrap.notary
        if not admission:
            raise DriverFailure("Hatch admission credential is missing", "vm_unavailable", 503)
        return replace(bootstrap, admission=admission, notary=notary)

    async def bootstrap_hatch(self, *, wake: bool = True, require_assigned: bool = True) -> MuseBootstrap:
        await self.auth_check()
        state = await self.session_state()
        status = str(state.get("status") or "unknown")
        vm_state = state.get("vm_state")
        if (wake or require_assigned) and status != "assigned":
            raise DriverFailure("Muse session assignment was not confirmed", "session_unavailable", 503)
        bootstrap = await self.bootstrap_page()
        if wake:
            await self.wake_vm(bootstrap)
        bootstrap = await self.refresh_hatch_token(bootstrap)
        return replace(bootstrap, session_status=status, vm_state=vm_state)

    async def close(self) -> None:
        await self.browser.close()
