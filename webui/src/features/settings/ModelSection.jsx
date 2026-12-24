const SUGGESTED_SOURCE_MODELS = [
    'gemini-flash-lite-nothinking',
    'gemini-flash-nothinking',
    'gemini-pro-nothinking',
    'gemini-flash-lite',
    'gemini-flash',
]

const SUGGESTED_TARGET_MODELS = [
    'gemini-flash-lite-nothinking',
    'muse-chat-nothinking',
    'muse-spark-nothinking',
    'muse-chat',
    'muse-spark',
    'gemini-flash-nothinking',
    'deepseek-v4-flash-nothinking',
    'deepseek-v4-flash',
    'grok-4.20-fast-nothinking',
]

function computeSharePercent(targets, weight) {
    const total = targets.reduce((sum, item) => sum + Math.max(0, Number(item?.weight || 0)), 0)
    if (total <= 0) {
        return '0.0'
    }
    return ((Math.max(0, Number(weight || 0)) / total) * 100).toFixed(1)
}

export default function ModelSection({ t, form, setForm }) {
    const routesList = Array.isArray(form.model_routes_list) ? form.model_routes_list : []

    const updateRoutes = (updater) => {
        setForm((prev) => ({
            ...prev,
            model_routes_list: updater(Array.isArray(prev.model_routes_list) ? prev.model_routes_list : []),
        }))
    }

    const addEmptyRule = () => {
        updateRoutes((prev) => [
            ...prev,
            {
                source: '',
                targets: [
                    { model: 'gemini-flash-lite-nothinking', weight: 50 },
                    { model: 'muse-chat-nothinking', weight: 50 },
                ],
            },
        ])
    }

    const addGeminiMusePreset = () => {
        updateRoutes((prev) => {
            const exists = prev.some((r) => String(r.source || '').trim().toLowerCase() === 'gemini-flash-lite-nothinking')
            if (exists) {
                return prev
            }
            return [
                ...prev,
                {
                    source: 'gemini-flash-lite-nothinking',
                    targets: [
                        { model: 'gemini-flash-lite-nothinking', weight: 50 },
                        { model: 'muse-chat-nothinking', weight: 50 },
                    ],
                },
            ]
        })
    }

    const removeRule = (ruleIdx) => {
        updateRoutes((prev) => prev.filter((_, i) => i !== ruleIdx))
    }

    const updateRuleSource = (ruleIdx, value) => {
        updateRoutes((prev) => prev.map((rule, i) => (i === ruleIdx ? { ...rule, source: value } : rule)))
    }

    const addTarget = (ruleIdx) => {
        updateRoutes((prev) => prev.map((rule, i) => (
            i === ruleIdx
                ? { ...rule, targets: [...rule.targets, { model: 'muse-spark-nothinking', weight: 20 }] }
                : rule
        )))
    }

    const removeTarget = (ruleIdx, targetIdx) => {
        updateRoutes((prev) => prev.map((rule, i) => (
            i === ruleIdx
                ? { ...rule, targets: rule.targets.filter((_, j) => j !== targetIdx) }
                : rule
        )))
    }

    const updateTargetField = (ruleIdx, targetIdx, field, value) => {
        updateRoutes((prev) => prev.map((rule, i) => {
            if (i !== ruleIdx) return rule
            return {
                ...rule,
                targets: rule.targets.map((target, j) => (
                    j === targetIdx
                        ? { ...target, [field]: field === 'weight' ? Math.max(0, Number(value || 0)) : value }
                        : target
                )),
            }
        }))
    }

    return (
        <div className="bg-card border border-border rounded-xl p-5 space-y-5">
            <h3 className="font-semibold">{t('settings.modelTitle')}</h3>

            <div className="space-y-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                    <div>
                        <h4 className="text-sm font-medium">{t('settings.modelRoutesTitle')}</h4>
                        <p className="text-xs text-muted-foreground">{t('settings.modelRoutesDesc')}</p>
                    </div>
                    <div className="flex flex-wrap gap-2">
                        <button
                            type="button"
                            onClick={addGeminiMusePreset}
                            className="px-3 py-1.5 rounded-lg border border-border bg-secondary/40 hover:bg-secondary text-xs font-medium"
                        >
                            {t('settings.modelRoutesPresetGeminiMuse')}
                        </button>
                        <button
                            type="button"
                            onClick={addEmptyRule}
                            className="px-3 py-1.5 rounded-lg bg-primary text-primary-foreground hover:opacity-90 text-xs font-medium"
                        >
                            + {t('settings.modelRoutesAddRule')}
                        </button>
                    </div>
                </div>

                <datalist id="model-routes-source-options">
                    {SUGGESTED_SOURCE_MODELS.map((m) => (
                        <option key={m} value={m} />
                    ))}
                </datalist>
                <datalist id="model-routes-target-options">
                    {SUGGESTED_TARGET_MODELS.map((m) => (
                        <option key={m} value={m} />
                    ))}
                </datalist>

                {routesList.length === 0 ? (
                    <p className="text-xs text-muted-foreground border border-dashed border-border rounded-lg px-3 py-3">
                        {t('settings.modelRoutesEmpty')}
                    </p>
                ) : (
                    <div className="space-y-3">
                        {routesList.map((rule, ruleIdx) => (
                            <div key={ruleIdx} className="border border-border rounded-lg p-3.5 space-y-3 bg-background/40">
                                <div className="flex flex-wrap items-end gap-2">
                                    <label className="flex-1 min-w-[220px] text-xs space-y-1">
                                        <span className="text-muted-foreground">{t('settings.modelRoutesSourceLabel')}</span>
                                        <input
                                            type="text"
                                            list="model-routes-source-options"
                                            value={rule.source}
                                            placeholder={t('settings.modelRoutesSourcePlaceholder')}
                                            onChange={(e) => updateRuleSource(ruleIdx, e.target.value)}
                                            className="w-full bg-background border border-border rounded-lg px-2.5 py-1.5 font-mono text-xs"
                                        />
                                    </label>
                                    <button
                                        type="button"
                                        onClick={() => addTarget(ruleIdx)}
                                        className="px-2.5 py-1.5 rounded-lg border border-border hover:bg-secondary text-xs"
                                    >
                                        + {t('settings.modelRoutesAddTarget')}
                                    </button>
                                    <button
                                        type="button"
                                        onClick={() => removeRule(ruleIdx)}
                                        className="px-2.5 py-1.5 rounded-lg border border-destructive/40 text-destructive hover:bg-destructive/10 text-xs"
                                    >
                                        {t('settings.modelRoutesRemoveRule')}
                                    </button>
                                </div>

                                <div className="space-y-2">
                                    {rule.targets.map((target, targetIdx) => (
                                        <div key={targetIdx} className="flex flex-wrap items-center gap-2">
                                            <input
                                                type="text"
                                                list="model-routes-target-options"
                                                value={target.model}
                                                placeholder={t('settings.modelRoutesTargetPlaceholder')}
                                                onChange={(e) => updateTargetField(ruleIdx, targetIdx, 'model', e.target.value)}
                                                className="flex-1 min-w-[200px] bg-background border border-border rounded-lg px-2.5 py-1.5 font-mono text-xs"
                                            />
                                            <div className="flex items-center gap-2">
                                                <span className="text-xs text-muted-foreground">{t('settings.modelRoutesWeightLabel')}</span>
                                                <input
                                                    type="range"
                                                    min={0}
                                                    max={100}
                                                    value={Math.min(100, Math.max(0, Number(target.weight || 0)))}
                                                    onChange={(e) => updateTargetField(ruleIdx, targetIdx, 'weight', e.target.value)}
                                                    className="w-24 accent-primary"
                                                />
                                                <input
                                                    type="number"
                                                    min={0}
                                                    max={1000000}
                                                    value={target.weight}
                                                    onChange={(e) => updateTargetField(ruleIdx, targetIdx, 'weight', e.target.value)}
                                                    className="w-20 bg-background border border-border rounded-lg px-2 py-1 text-xs font-mono text-right"
                                                />
                                                <span className="w-14 text-right text-xs font-mono text-muted-foreground">
                                                    {computeSharePercent(rule.targets, target.weight)}%
                                                </span>
                                            </div>
                                            {rule.targets.length > 1 && (
                                                <button
                                                    type="button"
                                                    onClick={() => removeTarget(ruleIdx, targetIdx)}
                                                    className="px-2 py-1 rounded border border-border hover:bg-destructive/10 hover:text-destructive text-xs"
                                                    aria-label="Remove target"
                                                >
                                                    ×
                                                </button>
                                            )}
                                        </div>
                                    ))}
                                </div>
                            </div>
                        ))}
                    </div>
                )}
            </div>

            <label className="text-sm space-y-2 block pt-2 border-t border-border">
                <span className="text-muted-foreground">{t('settings.modelAliases')}</span>
                <textarea
                    value={form.model_aliases_text}
                    onChange={(e) => setForm((prev) => ({ ...prev, model_aliases_text: e.target.value }))}
                    rows={8}
                    className="w-full bg-background border border-border rounded-lg px-3 py-2 font-mono text-xs"
                />
            </label>
        </div>
    )
}
