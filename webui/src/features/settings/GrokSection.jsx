export default function GrokSection({ t, form, setForm }) {
    const grok = form.grok || {}
    const updateGrok = (patch) => setForm((prev) => ({
        ...prev,
        grok: { ...(prev.grok || {}), ...patch },
    }))

    return (
        <div className="bg-card border border-border rounded-xl p-5 space-y-4">
            <h3 className="font-semibold">{t('settings.grokTitle')}</h3>
            <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
                <label className="flex items-start gap-3 rounded-lg border border-border bg-background/60 p-4">
                    <input
                        type="checkbox"
                        checked={Boolean(grok.enabled ?? true)}
                        onChange={(e) => updateGrok({ enabled: e.target.checked })}
                        className="mt-1 h-4 w-4 rounded border-border"
                    />
                    <div className="space-y-1">
                        <span className="text-sm font-medium block">{t('settings.grokEnabled')}</span>
                        <span className="text-xs text-muted-foreground block">{t('settings.grokEnabledDesc')}</span>
                    </div>
                </label>
                <label className="flex items-start gap-3 rounded-lg border border-border bg-background/60 p-4">
                    <input
                        type="checkbox"
                        checked={Boolean(grok.enable_nsfw ?? true)}
                        onChange={(e) => updateGrok({ enable_nsfw: e.target.checked })}
                        className="mt-1 h-4 w-4 rounded border-border"
                    />
                    <div className="space-y-1">
                        <span className="text-sm font-medium block">{t('settings.grokEnableNsfw')}</span>
                        <span className="text-xs text-muted-foreground block">{t('settings.grokEnableNsfwDesc')}</span>
                    </div>
                </label>
                <label className="flex items-start gap-3 rounded-lg border border-border bg-background/60 p-4">
                    <input
                        type="checkbox"
                        checked={Boolean(grok.dynamic_statsig ?? false)}
                        onChange={(e) => updateGrok({ dynamic_statsig: e.target.checked })}
                        className="mt-1 h-4 w-4 rounded border-border"
                    />
                    <div className="space-y-1">
                        <span className="text-sm font-medium block">{t('settings.grokDynamicStatsig')}</span>
                        <span className="text-xs text-muted-foreground block">{t('settings.grokDynamicStatsigDesc')}</span>
                    </div>
                </label>
                <label className="flex items-start gap-3 rounded-lg border border-border bg-background/60 p-4">
                    <input
                        type="checkbox"
                        checked={Boolean(grok.show_search_sources ?? false)}
                        onChange={(e) => updateGrok({ show_search_sources: e.target.checked })}
                        className="mt-1 h-4 w-4 rounded border-border"
                    />
                    <div className="space-y-1">
                        <span className="text-sm font-medium block">{t('settings.grokShowSearchSources')}</span>
                        <span className="text-xs text-muted-foreground block">{t('settings.grokShowSearchSourcesDesc')}</span>
                    </div>
                </label>
                <label className="text-sm space-y-2">
                    <span className="text-muted-foreground">{t('settings.grokCfClearance')}</span>
                    <input
                        type="text"
                        value={grok.cf_clearance || ''}
                        onChange={(e) => updateGrok({ cf_clearance: e.target.value })}
                        placeholder="cf_clearance=..."
                        className="w-full bg-background border border-border rounded-lg px-3 py-2 font-mono text-xs"
                    />
                </label>
                <label className="text-sm space-y-2">
                    <span className="text-muted-foreground">{t('settings.grokUserAgent')}</span>
                    <input
                        type="text"
                        value={grok.user_agent || ''}
                        onChange={(e) => updateGrok({ user_agent: e.target.value })}
                        placeholder="Mozilla/5.0 ..."
                        className="w-full bg-background border border-border rounded-lg px-3 py-2 font-mono text-xs"
                    />
                </label>
            </div>
        </div>
    )
}
