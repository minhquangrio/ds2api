import { useEffect, useState } from 'react'
import { X, Gauge, RotateCw, AlertCircle, Clock, Calendar, Sparkles } from 'lucide-react'
import clsx from 'clsx'

// Muse.ai publishes no usage API: the numbers come from the Settings → Usage
// panel that the worker reads in a browser context. Fields are therefore
// reported exactly as upstream printed them, and a panel that could not be
// parsed is shown as an explicit error instead of an invented allowance.
export default function MuseQuotaModal({
    show,
    account,
    apiFetch,
    t,
    onClose,
}) {
    const [loading, setLoading] = useState(true)
    const [refreshing, setRefreshing] = useState(false)
    const [error, setError] = useState(null)
    const [data, setData] = useState(null)

    const fetchQuota = async (forceRefresh = false) => {
        if (!account) return
        if (forceRefresh) setRefreshing(true)
        else setLoading(true)
        setError(null)

        try {
            const identifier = account.identifier || account.name || account.email || ''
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

    useEffect(() => {
        if (show && account) fetchQuota(false)
    }, [show, account])

    if (!show || !account) return null

    const formatCheckedAt = (ts) => {
        if (!ts) return ''
        try {
            return new Date(Number(ts) * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
        } catch {
            return ''
        }
    }

    const usedPct = typeof data?.weekly_used_pct === 'number' ? data.weekly_used_pct : null
    const remainingPct = usedPct === null ? null : Math.max(0, Math.min(100, 100 - usedPct))
    const extraPct = typeof data?.extra_used_pct === 'number' ? data.extra_used_pct : null
    const quotaError = data?.quota_error
    const unreadable = data && usedPct === null && !quotaError

    const barColor = (used) => {
        if (used >= 90) return 'from-rose-500 to-red-600'
        if (used >= 75) return 'from-amber-500 to-yellow-500'
        return 'from-emerald-500 to-teal-400'
    }

    return (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-sm p-4 animate-in fade-in">
            <div className="bg-card w-full max-w-xl rounded-2xl border border-border shadow-2xl overflow-hidden flex flex-col max-h-[90vh] animate-in zoom-in-95">
                <div className="p-4 sm:p-5 border-b border-border flex items-center justify-between bg-muted/30">
                    <div className="flex items-center gap-3 min-w-0">
                        <div className="w-10 h-10 rounded-xl bg-primary/10 text-primary border border-primary/20 flex items-center justify-center shrink-0 shadow-sm">
                            <Gauge className="w-5 h-5" />
                        </div>
                        <div className="min-w-0">
                            <div className="flex items-center gap-2">
                                <h3 className="font-bold text-base sm:text-lg truncate">
                                    {t('accountManager.quota.museTitle')}
                                </h3>
                                {data?.plan && (
                                    <span className="px-2 py-0.5 rounded-full text-xs font-bold uppercase tracking-wider shrink-0 border bg-purple-500/10 text-purple-500 border-purple-500/30">
                                        {data.plan}
                                    </span>
                                )}
                            </div>
                            <p className="text-xs text-muted-foreground truncate">
                                {account.name || account.identifier}
                            </p>
                        </div>
                    </div>
                    <div className="flex items-center gap-1">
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

                <div className="p-4 sm:p-6 overflow-y-auto space-y-5">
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
                                <button
                                    onClick={() => fetchQuota(true)}
                                    className="px-3 py-1 bg-destructive/20 hover:bg-destructive/30 rounded text-xs font-medium transition-colors"
                                >
                                    {t('accountManager.quota.refresh')}
                                </button>
                            </div>
                        </div>
                    )}

                    {data?.status === 'expired' && !loading && (
                        <div className="p-4 rounded-xl border border-destructive/30 bg-destructive/10 text-destructive text-sm">
                            {t('accountManager.quota.museSessionExpired')}
                        </div>
                    )}

                    {data && !loading && data.status !== 'expired' && (
                        <>
                            {(quotaError || unreadable) && (
                                <div className="p-4 rounded-xl border border-amber-500/30 bg-amber-500/10 text-amber-600 text-sm space-y-1">
                                    <p className="font-semibold">{t('accountManager.quota.museUnreadable')}</p>
                                    {quotaError && <p className="text-xs opacity-90">{quotaError}</p>}
                                </div>
                            )}

                            <div className="p-4 sm:p-5 rounded-xl border border-border bg-gradient-to-br from-card to-muted/40 shadow-sm space-y-3">
                                <div className="flex items-center justify-between">
                                    <div className="flex items-center gap-2">
                                        <Clock className="w-4 h-4 text-primary" />
                                        <span className="font-semibold text-sm">
                                            {t('accountManager.quota.museWeeklyUsed')}
                                        </span>
                                    </div>
                                    {data.weekly_reset && (
                                        <span className="text-xs font-medium px-2 py-0.5 rounded-md bg-secondary text-secondary-foreground border border-border/50">
                                            {t('accountManager.quota.museWeeklyReset', { date: data.weekly_reset })}
                                        </span>
                                    )}
                                </div>
                                {usedPct === null ? (
                                    <div className="text-xs text-muted-foreground italic">—</div>
                                ) : (
                                    <>
                                        <div className="flex items-baseline gap-2">
                                            <span className="text-2xl font-bold text-foreground">{usedPct}%</span>
                                            <span className="text-xs text-muted-foreground">
                                                {remainingPct}% {t('accountManager.available')}
                                            </span>
                                        </div>
                                        <div className="h-3 w-full bg-secondary rounded-full overflow-hidden p-0.5 border border-border/40">
                                            <div
                                                className={clsx('h-full rounded-full transition-all duration-500 bg-gradient-to-r', barColor(usedPct))}
                                                style={{ width: `${remainingPct}%` }}
                                            />
                                        </div>
                                    </>
                                )}
                            </div>

                            {(data.extra_left || extraPct !== null) && (
                                <div className="p-3.5 rounded-xl border border-border bg-card/60 space-y-2">
                                    <div className="flex items-center justify-between text-xs">
                                        <span className="font-medium text-muted-foreground flex items-center gap-1.5">
                                            <Sparkles className="w-3.5 h-3.5 text-amber-500" />
                                            {t('accountManager.quota.museExtraLeft')}
                                        </span>
                                        {data.extra_expires === 'never' && (
                                            <span className="text-[11px] text-muted-foreground">
                                                {t('accountManager.quota.museNeverExpires')}
                                            </span>
                                        )}
                                    </div>
                                    <div className="text-sm font-bold text-foreground">
                                        {data.extra_left || '—'}
                                    </div>
                                    {extraPct !== null && (
                                        <>
                                            <div className="h-1.5 w-full bg-secondary rounded-full overflow-hidden">
                                                <div
                                                    className={clsx('h-full rounded-full transition-all duration-300 bg-gradient-to-r', barColor(extraPct))}
                                                    style={{ width: `${Math.max(0, Math.min(100, 100 - extraPct))}%` }}
                                                />
                                            </div>
                                            <div className="text-[10px] text-muted-foreground">
                                                {t('accountManager.quota.museExtraUsed')}: {extraPct}%
                                            </div>
                                        </>
                                    )}
                                </div>
                            )}

                            <div className="flex items-center justify-between text-[11px] text-muted-foreground px-1">
                                <span className="flex items-center gap-1">
                                    <Calendar className="w-3 h-3" />
                                    {data.session_status ? `session: ${data.session_status}` : ''}
                                    {data.vm_state ? ` · vm: ${data.vm_state}` : ''}
                                </span>
                                {data.checked_at && (
                                    <span>{t('accountManager.quota.museCheckedAt', { time: formatCheckedAt(data.checked_at) })}</span>
                                )}
                            </div>
                        </>
                    )}
                </div>

                <div className="p-4 border-t border-border flex justify-end bg-muted/20">
                    <button
                        onClick={onClose}
                        className="px-4 py-2 text-xs font-medium bg-secondary text-secondary-foreground hover:bg-secondary/80 rounded-lg transition-colors"
                    >
                        {t('actions.close')}
                    </button>
                </div>
            </div>
        </div>
    )
}
