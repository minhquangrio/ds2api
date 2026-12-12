// Navigation targets that come from the API (release page, OAuth authorize URL)
// must be scheme-checked. React 18 renders `javascript:` hrefs with only a
// warning, so a tampered or hostile API response would otherwise execute script
// in the admin origin, where the panel JWT lives.
export function safeHref(value, fallback = '') {
    const raw = String(value || '').trim()
    if (!raw) return fallback
    try {
        const url = new URL(raw)
        if (url.protocol === 'https:' || url.protocol === 'http:') {
            return raw
        }
    } catch (_e) {
        return fallback
    }
    return fallback
}
