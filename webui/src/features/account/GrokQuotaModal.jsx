import { useEffect, useState } from 'react'
import { X, Gauge, RotateCw, AlertCircle, ShieldCheck, Clock } from 'lucide-react'
import clsx from 'clsx'

export default function GrokQuotaModal({
    show,
    account,
    apiFetch,
    t,
    onClose,
    onMessage,
}) {
    const [loading, setLoading] = useState(true)
    const [refreshing, setRefreshing] = useState(false)
    const [nsfwLoading, setNsfwLoading] = useState(false)
    const [error, setError] = useState(null)
    const [data, setData] = useState(null)

    const identifier = account ? (account.identifier || account.name || account.email || '') : ''

    const fetchQuota = async (forceRefresh = false) => {
        if (!account) return
        if (forceRefresh) setRefreshing(true)
        else setLoading(true)
        setError(null)
        try {
            const url = `/admin/accounts/${encodeURIComponent(identifier)}/quota${forceRefresh ? '?refresh=true' : ''}`
            const res = await apiFetch(url)
            const json = await res.json()
            if (!res.ok) {
                throw new Error(json.detail || json.message || t('accountManager.quota.loadFailed', { error: res.status }))
            }
            setData(json)
        } catch (err) {
            setError(err.message || String(err))
        } finally {
            setLoading(false)
            setRefreshing(false)
        }
    }

    const handleEnableNSFW = async () => {
        if (!identifier) return
        setNsfwLoading(true)
        try {
            const res = await apiFetch(`/admin/accounts/${encodeURIComponent(identifier)}/grok/nsfw`, {
                method: 'POST',
            })
            const json = await res.json()
            if (!res.ok) {
                throw new Error(json.detail || json.message || t('actions.failed'))
            }
            onMessage?.('success', t('accountManager.quota.grokNsfwSuccess'))
        } catch (err) {
            onMessage?.('error', err.message || String(err))
        } finally {
            setNsfwLoading(false)
        }
    }

    useEffect(() => {
        if (show && account) fetchQuota(false)
    }, [show, account])

    if (!show || !account) return null

    const windows = Array.isArray(data?.windows) ? data.windows : []

    return (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-sm p-4 animate-in fade-in">
            <div className="bg-card w-full max-w-xl rounded-2xl border border-border shadow-2xl overflow-hidden flex flex-col max-h-[90vh] animate-in zoom-in-95">
                <div className="p-4 sm:p-5 border-b border-border flex items-center justify-between bg-muted/30">
                    <div className="flex items-center gap-3 min-w-0">
                        <div className="w-10 h-10 rounded-xl bg-orange-500/10 text-orange-400 border border-orange-500/20 flex items-center justify-center shrink-0 shadow-sm">
                            <Gauge className="w-5 h-5" />
                        </div>
                        <div className="min-w-0">
                            <div className="flex items-center gap-2">
                                <h3 className="font-bold text-base sm:text-lg truncate">
                                    {t('accountManager.quota.grokTitle')}
                                </h3>
                                {(data?.tier || account.grok_tier) && (
                                    <span className="px-2 py-0.5 rounded-full text-xs font-bold uppercase tracking-wider shrink-0 border bg-orange-500/10 text-orange-400 border-orange-500/30">
                                        {data?.tier || account.grok_tier}
                                    </span>
                                )}
                            </div>
                            <p className="text-xs text-muted-foreground truncate">
                                {account.name || identifier}
                            </p>
                        </div>
                    </div>
                    <div className="flex items-center gap-1.5">
                        <button
                            type="button"
                            onClick={handleEnableNSFW}
                            disabled={nsfwLoading || loading}
                            className="flex items-center gap-1 px-2.5 py-1.5 text-xs font-medium rounded-lg border border-orange-500/30 bg-orange-500/10 text-orange-400 hover:bg-orange-500/20 transition-colors disabled:opacity-50"
                            title={t('accountManager.quota.grokNsfwButton')}
                        >
                            <ShieldCheck className="w-3.5 h-3.5" />
                            <span>{nsfwLoading ? '...' : t('accountManager.quota.grokNsfwButton')}</span>
                        </button>
                        <button
                            onClick={() => fetchQuota(true)}
                            disabled={refreshing || loading}
                            title={t('accountManager.quota.refresh')}
                            className="p-2 text-muted-foreground hover:text-foreground hover:bg-secondary rounded-lg transition-colors disabled:opacity-50"
                        >
                            <RotateCw className={clsx('w-4 h-4', refreshing && 'animate-spin text-primary')} />
                        </button>
                        <button
                            onClick={onClose}
                            className="p-2 text-muted-foreground hover:text-foreground hover:bg-secondary rounded-lg transition-colors"
                        >
                            <X className="w-5 h-5" />
                        </button>
                    </div>
                </div>

                <div className="p-4 sm:p-6 overflow-y-auto space-y-4">
                    {loading && (
                        <div className="py-16 flex flex-col items-center justify-center gap-3 text-muted-foreground">
                            <div className="w-8 h-8 border-3 border-primary border-t-transparent rounded-full animate-spin" />
                            <span className="text-sm">{t('accountManager.quota.refreshing')}</span>
                        </div>
                    )}

                    {error && !loading && (
                        <div className="p-4 rounded-xl border border-destructive/30 bg-destructive/10 text-destructive flex items-start gap-3">
                            <AlertCircle className="w-5 h-5 shrink-0 mt-0.5" />
                            <div className="text-sm space-y-2">
                                <p className="font-semibold">{t('actions.failed')}</p>
                                <p className="text-xs opacity-90">{error}</p>
                            </div>
                        </div>
                    )}

                    {!loading && !error && (
                        <div className="grid grid-cols-1 gap-3">
                            {windows.map((w) => {
                                const total = Number(w.total || 0)
                                const remaining = Number(w.remaining || 0)
                                const pct = total > 0 ? Math.max(0, Math.min(100, Math.round((remaining / total) * 100))) : 0
                                return (
                                    <div key={w.mode} className="p-3.5 rounded-xl border border-border bg-card/70 space-y-2">
                                        <div className="flex items-center justify-between text-xs">
                                            <span className="font-semibold font-mono text-foreground">{w.mode}</span>
                                            {w.available ? (
                                                <span className="text-muted-foreground flex items-center gap-1">
                                                    <Clock className="w-3 h-3" />
                                                    {Math.round((w.window_seconds || 0) / 60)}m
                                                </span>
                                            ) : (
                                                <span className="text-amber-500">{w.error || 'N/A'}</span>
                                            )}
                                        </div>
                                        {w.available && (
                                            <>
                                                <div className="flex items-baseline justify-between text-xs">
                                                    <span className="font-bold text-sm text-foreground">{remaining} / {total}</span>
                                                    <span className="text-muted-foreground">{pct}%</span>
                                                </div>
                                                <div className="h-2 w-full bg-secondary rounded-full overflow-hidden">
                                                    <div
                                                        className={clsx(
                                                            'h-full rounded-full transition-all duration-500',
                                                            pct <= 15 ? 'bg-rose-500' : pct <= 35 ? 'bg-amber-500' : 'bg-emerald-500'
                                                        )}
                                                        style={{ width: `${pct}%` }}
                                                    />
                                                </div>
                                            </>
                                        )}
                                    </div>
                                )
                            })}
                        </div>
                    )}
                </div>
            </div>
        </div>
    )
}
