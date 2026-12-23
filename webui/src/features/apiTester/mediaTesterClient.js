export function getModelKind(modelID) {
    const clean = String(modelID || '').trim().toLowerCase()
    if (
        clean === 'muse-image' ||
        clean === 'muse/image' ||
        clean === 'image' ||
        clean.startsWith('grok-imagine-image')
    ) {
        return 'image'
    }
    if (
        clean === 'muse-video' ||
        clean === 'muse/video' ||
        clean === 'video' ||
        clean === 'grok-imagine-video'
    ) {
        return 'video'
    }
    return 'chat'
}

export async function extractApiErrorMessage(res, fallbackMsg) {
    let raw = ''
    try {
        raw = await res.text()
    } catch {
        return fallbackMsg
    }
    if (!raw) return fallbackMsg
    try {
        const data = JSON.parse(raw)
        const fromErrorObject = data?.error?.message
        const fromErrorString = typeof data?.error === 'string' ? data.error : ''
        const detail = typeof data?.detail === 'string' ? data.detail : ''
        const msg = typeof data?.message === 'string' ? data.message : ''
        return fromErrorObject || fromErrorString || detail || msg || fallbackMsg
    } catch {
        return raw.length > 240 ? `${raw.slice(0, 240)}...` : raw
    }
}

function sleepWithSignal(ms, signal) {
    return new Promise((resolve, reject) => {
        if (signal?.aborted) {
            reject(new DOMException('Aborted', 'AbortError'))
            return
        }
        const timer = setTimeout(() => {
            signal?.removeEventListener('abort', onAbort)
            resolve()
        }, ms)
        function onAbort() {
            clearTimeout(timer)
            reject(new DOMException('Aborted', 'AbortError'))
        }
        signal?.addEventListener('abort', onAbort, { once: true })
    })
}

function normalizeImageItems(items = []) {
    return items
        .map((item, idx) => {
            const mime = item?.content_type || 'image/png'
            const src = item?.b64_json
                ? `data:${mime};base64,${item.b64_json}`
                : (item?.url || '')
            if (!src) return null
            return {
                src,
                contentType: mime,
                width: Number(item?.width || 0),
                height: Number(item?.height || 0),
                filename: `muse-image-${idx + 1}.${mime.split('/')[1] || 'png'}`,
            }
        })
        .filter(Boolean)
}

export async function runImageTest({
    model,
    prompt,
    attachedFiles,
    authHeaders,
    signal,
    fallbackError,
    onProgress,
}) {
    const refFiles = (attachedFiles || []).map((f) => f?.rawFile).filter(Boolean)
    const isEdit = refFiles.length > 0
    let res

    if (isEdit) {
        const form = new FormData()
        form.append('model', model)
        form.append('prompt', prompt)
        form.append('n', '1')
        form.append('response_format', 'b64_json')
        form.append('async', 'true')
        for (const file of refFiles) {
            form.append('image[]', file)
        }
        const headers = { ...authHeaders }
        delete headers['Content-Type']
        res = await fetch('/v1/images/edits', { method: 'POST', headers, body: form, signal })
    } else {
        res = await fetch('/v1/images/generations', {
            method: 'POST',
            headers: { ...authHeaders, 'Content-Type': 'application/json' },
            body: JSON.stringify({
                model,
                prompt,
                n: 1,
                response_format: 'b64_json',
                async: true,
            }),
            signal,
        })
    }

    if (!res.ok) {
        throw new Error(await extractApiErrorMessage(res, fallbackError))
    }

    let payload = await res.json()
    if (res.status === 202 && payload?.id) {
        const taskId = payload.id
        onProgress?.({ stage: payload.stage || payload.status || 'queued', progress: Number(payload.progress || 5) })
        while (true) {
            await sleepWithSignal(1500, signal)
            const pollRes = await fetch(`/v1/images/tasks/${encodeURIComponent(taskId)}`, {
                headers: { Authorization: authHeaders.Authorization },
                signal,
            })
            if (!pollRes.ok) {
                throw new Error(await extractApiErrorMessage(pollRes, fallbackError))
            }
            payload = await pollRes.json()
            onProgress?.({ stage: payload.stage || payload.status || 'processing', progress: Number(payload.progress || 0) })
            if (payload.status === 'completed') break
            if (payload.status === 'failed' || payload.status === 'interrupted') {
                throw new Error(payload?.error?.message || fallbackError)
            }
        }
    }

    const images = normalizeImageItems(payload?.data || [])
    if (images.length === 0) {
        throw new Error(fallbackError)
    }
    return {
        statusCode: 200,
        images,
        usage: payload?.usage || {},
    }
}

export async function runVideoTest({
    model,
    prompt,
    attachedFiles,
    authHeaders,
    signal,
    fallbackError,
    onProgress,
}) {
    const refFiles = (attachedFiles || []).map((f) => f?.rawFile).filter(Boolean)
    let res

    if (refFiles.length > 0) {
        const form = new FormData()
        form.append('model', model)
        form.append('prompt', prompt)
        form.append('input_reference', refFiles[0])
        const headers = { ...authHeaders }
        delete headers['Content-Type']
        res = await fetch('/v1/videos', { method: 'POST', headers, body: form, signal })
    } else {
        res = await fetch('/v1/videos', {
            method: 'POST',
            headers: { ...authHeaders, 'Content-Type': 'application/json' },
            body: JSON.stringify({ model, prompt }),
            signal,
        })
    }

    if (!res.ok) {
        throw new Error(await extractApiErrorMessage(res, fallbackError))
    }

    let task = await res.json()
    const videoId = task?.id
    if (!videoId) {
        throw new Error(fallbackError)
    }
    onProgress?.({ stage: task.stage || task.status || 'queued', progress: Number(task.progress || 5) })

    while (task.status !== 'completed') {
        if (task.status === 'failed' || task.status === 'interrupted') {
            throw new Error(task?.error?.message || fallbackError)
        }
        await sleepWithSignal(2500, signal)
        const pollRes = await fetch(`/v1/videos/${encodeURIComponent(videoId)}`, {
            headers: { Authorization: authHeaders.Authorization },
            signal,
        })
        if (!pollRes.ok) {
            throw new Error(await extractApiErrorMessage(pollRes, fallbackError))
        }
        task = await pollRes.json()
        onProgress?.({ stage: task.stage || task.status || 'processing', progress: Number(task.progress || 0) })
    }

    const contentRes = await fetch(`/v1/videos/${encodeURIComponent(videoId)}/content`, {
        headers: { Authorization: authHeaders.Authorization },
        signal,
    })
    if (!contentRes.ok) {
        throw new Error(await extractApiErrorMessage(contentRes, fallbackError))
    }
    const blob = await contentRes.blob()
    const videoUrl = URL.createObjectURL(blob)
    const ext = (blob.type || '').includes('webm') ? 'webm' : 'mp4'
    return {
        statusCode: 200,
        videoUrl,
        videoMime: blob.type || 'video/mp4',
        videoFilename: `muse-video-${videoId}.${ext}`,
    }
}
