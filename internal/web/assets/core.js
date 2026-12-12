export const state = {
  session: null,
  csrf: '',
  pulse: null,
  drawerOpen: false,
}

export function esc(v) {
  return String(v ?? '').replace(/[&<>"']/g, (c) => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
  }[c]))
}

export function num(v) {
  if (v === null || v === undefined || v === '') return '-'
  const n = Number(v)
  return Number.isFinite(n) ? new Intl.NumberFormat('zh-CN').format(n) : String(v)
}

export function compactNum(v) {
  const n = Number(v || 0)
  if (!Number.isFinite(n)) return '-'
  if (n >= 1e9) return `${(n / 1e9).toFixed(2)}B`
  if (n >= 1e6) return `${(n / 1e6).toFixed(2)}M`
  if (n >= 1e3) return `${(n / 1e3).toFixed(2)}K`
  return String(Math.round(n))
}

export function money(v, sym = '$') {
  if (v === null || v === undefined || v === '') return '-'
  const s = String(v)
  return s.startsWith('-') ? `-${sym}${s.slice(1)}` : `${sym}${s}`
}

export function dateTime(v) {
  if (!v) return '-'
  const d = new Date(v)
  if (Number.isNaN(d.getTime())) return String(v)
  const p = (x) => String(x).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
}

export function shortTime(v) {
  if (!v) return ''
  const d = new Date(v)
  if (Number.isNaN(d.getTime())) return String(v)
  const p = (x) => String(x).padStart(2, '0')
  return `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}

export function durationMs(v) {
  if (v === null || v === undefined) return '-'
  const n = Number(v)
  if (!Number.isFinite(n)) return '-'
  return n >= 1000 ? `${(n / 1000).toFixed(2)}s` : `${Math.round(n)}ms`
}

export function toQuery(params) {
  const sp = new URLSearchParams()
  for (const [k, v] of Object.entries(params || {})) {
    if (v === null || v === undefined || v === '') continue
    if (Array.isArray(v)) {
      v.forEach((item) => { if (item !== '' && item != null) sp.append(k, String(item)) })
    } else {
      sp.set(k, String(v))
    }
  }
  const s = sp.toString()
  return s ? `?${s}` : ''
}

export async function api(path, opts = {}) {
  const method = opts.method || (opts.body !== undefined ? 'POST' : 'GET')
  const headers = { ...(opts.headers || {}) }
  if (opts.body !== undefined) headers['Content-Type'] = 'application/json'
  if (method !== 'GET' && state.csrf) headers['x-csrf-token'] = state.csrf
  const resp = await fetch(path, {
    method,
    credentials: 'same-origin',
    headers,
    body: opts.body !== undefined ? JSON.stringify(opts.body) : undefined,
  })
  if (resp.status === 401 && !opts.allowUnauthorized) {
    if (window.location.pathname !== '/login') {
      window.location.assign('/login')
    }
    throw new Error('会话已失效')
  }
  if (resp.status === 204) return null
  const data = await resp.json().catch(() => null)
  if (!resp.ok) {
    const msg = data?.error || (typeof data?.detail === 'string' ? data.detail : '') || `HTTP ${resp.status}`
    const err = new Error(msg)
    err.status = resp.status
    throw err
  }
  return data
}

let toastTimer = null
export function notify(text, kind = 'ok') {
  let el = document.getElementById('toast')
  if (!el) {
    el = document.createElement('div')
    el.id = 'toast'
    document.body.appendChild(el)
  }
  el.className = `toast ${kind}`
  el.textContent = text
  el.style.display = 'block'
  clearTimeout(toastTimer)
  toastTimer = setTimeout(() => { el.style.display = 'none' }, 4200)
}

export function openModal({ title, bodyHTML, wide = false, footerHTML = '', onMount }) {
  closeModal()
  const bd = document.createElement('div')
  bd.id = 'modal-root'
  bd.className = 'modal-backdrop'
  bd.innerHTML = `
    <div class="modal ${wide ? 'wide' : ''}" role="dialog" aria-modal="true">
      <div class="modal-head">
        <span>${esc(title)}</span>
        <button type="button" class="btn ghost sm" data-close>关闭</button>
      </div>
      <div class="modal-body">${bodyHTML}</div>
      ${footerHTML ? `<div class="modal-foot">${footerHTML}</div>` : ''}
    </div>`
  bd.addEventListener('click', (e) => {
    if (e.target === bd || e.target.closest('[data-close]')) closeModal()
  })
  document.body.appendChild(bd)
  if (onMount) onMount(bd)
  return bd
}

export function closeModal() {
  document.getElementById('modal-root')?.remove()
}

export function renderBarChart(items, labelFn, valFn, fmtFn, color = '#145348') {
  if (!items || !items.length) return `<div class="muted" style="padding:20px;text-align:center">暂无数据</div>`
  const max = Math.max(...items.map(valFn), 0.000001)
  const rowH = 26
  const h = items.length * rowH + 10
  return `
    <svg class="svg-chart" viewBox="0 0 720 ${h}" style="max-height:${Math.max(120, h)}px">
      ${items.map((it, i) => {
        const val = valFn(it)
        const w = Math.max(2, (val / max) * 410)
        const y = i * rowH + 6
        return `
          <text x="0" y="${y + 13}" font-size="11.5" fill="#16181A" font-family="var(--mono)">${esc(labelFn(it).slice(0, 26))}</text>
          <rect x="200" y="${y + 2}" width="${w.toFixed(1)}" height="15" rx="1" fill="${color}"/>
          <text x="${208 + w}" y="${y + 13}" font-size="11.5" fill="#5C6268" font-family="var(--mono)">${esc(fmtFn(val, it))}</text>`
      }).join('')}
    </svg>`
}

export function renderLineChart(rows, seriesList, yUnit = '', height = 180) {
  if (!rows || !rows.length) return `<div class="muted" style="padding:20px;text-align:center">暂无数据</div>`
  const W = 640, H = height, padL = 50, padR = 16, padT = 16, padB = 26
  const plotW = W - padL - padR
  const plotH = H - padT - padB
  let maxVal = 0
  for (const s of seriesList) {
    for (const r of rows) {
      const v = s.get(r)
      if (v !== null && v !== undefined && Number.isFinite(v) && v > maxVal) maxVal = v
    }
  }
  if (maxVal <= 0) maxVal = 1
  const xFor = (i) => padL + (rows.length === 1 ? plotW / 2 : (i / (rows.length - 1)) * plotW)
  const yFor = (v) => padT + plotH - (v / maxVal) * plotH

  const gridLines = [0, 0.5, 1].map((frac) => {
    const y = padT + plotH * (1 - frac)
    const lbl = compactNum(maxVal * frac) + (yUnit ? ` ${yUnit}` : '')
    return `<line x1="${padL}" y1="${y}" x2="${W - padR}" y2="${y}" stroke="#ECEAE3"/><text x="${padL - 6}" y="${y + 4}" text-anchor="end" font-size="10.5" fill="#888E94" font-family="var(--mono)">${esc(lbl)}</text>`
  }).join('')

  const xLabels = [0, Math.floor((rows.length - 1) / 2), rows.length - 1]
    .filter((v, idx, arr) => arr.indexOf(v) === idx)
    .map((idx) => `<text x="${xFor(idx)}" y="${H - 6}" text-anchor="middle" font-size="10.5" fill="#888E94" font-family="var(--mono)">${esc(shortTime(rows[idx].bucket))}</text>`)
    .join('')

  const paths = seriesList.map((s) => {
    let d = ''
    rows.forEach((r, i) => {
      const v = s.get(r)
      if (v === null || v === undefined || !Number.isFinite(v)) return
      d += `${d ? 'L' : 'M'}${xFor(i).toFixed(1)},${yFor(v).toFixed(1)} `
    })
    return d ? `<path d="${d}" fill="none" stroke="${s.color}" stroke-width="1.8"/>` : ''
  }).join('')

  const legend = seriesList.map((s) => `<span style="display:inline-flex;align-items:center;gap:5px;font-size:11.5px;color:#5C6268"><i style="display:inline-block;width:10px;height:2px;background:${s.color}"></i>${esc(s.name)}</span>`).join(' ')

  return `
    <div style="display:flex;gap:12px;margin-bottom:6px;flex-wrap:wrap">${legend}</div>
    <svg class="svg-chart" viewBox="0 0 ${W} ${H}">${gridLines}${xLabels}${paths}</svg>`
}

export function timeRangeHTML(tr, cycles = []) {
  const opts = [
    ['today', '今日'], ['1h', '1小时'], ['24h', '24小时'], ['7d', '7天'], ['30d', '30天'], ['cycle', '按账期'], ['all', '全部'], ['custom', '自定义'],
  ]
  return `
    <div class="actions">
      <select class="select" data-tr="range">
        ${opts.map(([v, l]) => `<option value="${v}" ${tr.range === v ? 'selected' : ''}>${l}</option>`).join('')}
      </select>
      ${tr.range === 'cycle' && cycles.length ? `
        <select class="select" data-tr="cycle">
          ${cycles.map((c) => `<option value="${esc(c.name)}" ${tr.cycle === c.name ? 'selected' : ''}>${esc(c.name)} (${esc(c.status)})</option>`).join('')}
        </select>` : ''}
      ${tr.range === 'custom' ? `
        <input class="input" type="datetime-local" data-tr="start" value="${esc(tr.start || '')}">
        <input class="input" type="datetime-local" data-tr="end" value="${esc(tr.end || '')}">` : ''}
    </div>`
}

export function bindTimeRange(root, tr, onChange) {
  root.querySelectorAll('[data-tr]').forEach((el) => {
    el.addEventListener('change', () => {
      tr[el.dataset.tr] = el.value
      onChange()
    })
  })
}

export function navigate(path) {
  if (window.location.pathname + window.location.search === path) return
  window.history.pushState({}, '', path)
  renderRoute()
}

let currentRender = null
export function registerRenderer(fn) {
  currentRender = fn
}
export function renderRoute() {
  if (currentRender) currentRender()
}

window.addEventListener('popstate', renderRoute)

// Boot module imports views & admin dynamically cleanly
Promise.all([import('./views.js'), import('./admin.js')]).then(([views, admin]) => {
  views.initApp(admin.renderAdmin)
})
