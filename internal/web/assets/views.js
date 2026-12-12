import {
  api, bindTimeRange, closeModal, compactNum, dateTime, durationMs, esc,
  money, navigate, notify, num, openModal, registerRenderer, renderBarChart,
  renderLineChart, renderRoute, state, timeRangeHTML, toQuery,
} from './core.js'

let adminRenderer = null
let pulseTimer = null

export async function initApp(renderAdminFn) {
  adminRenderer = renderAdminFn
  registerRenderer(routeView)

  const path = window.location.pathname
  if (path === '/login' || path === '/admin/login') {
    renderLogin()
    return
  }

  try {
    state.session = await api('/api/session', { allowUnauthorized: true })
    if (!state.session) {
      window.location.assign('/login')
      return
    }
    state.csrf = state.session.csrf_token || ''
  } catch {
    window.location.assign('/login')
    return
  }

  loadPulse()
  pulseTimer = setInterval(loadPulse, 30_000)
  routeView()
}

async function loadPulse() {
  try {
    state.pulse = await api('/api/site/pulse', { allowUnauthorized: true })
    const el = document.getElementById('pulse-indicator')
    if (el && state.pulse) {
      const cpaOK = state.pulse.cpa?.reachable
      const workerOK = state.pulse.worker?.healthy
      const backlog = state.pulse.worker?.backlog || 0
      const cls = cpaOK && workerOK ? (backlog > 500 ? 'warn' : 'ok') : 'err'
      const label = cpaOK && workerOK ? (backlog > 0 ? `同步队列 ${backlog}` : '系统正常') : '依赖异常'
      el.innerHTML = `<span class="dot ${cls}"></span><span>${esc(label)}</span>`
    }
  } catch {
    // ignore background pulse failures
  }
}

function renderLogin() {
  let mode = window.location.pathname === '/admin/login' ? 'management' : 'api-key'
  const app = document.getElementById('app')
  const draw = () => {
    app.innerHTML = `
      <main class="login-wrap">
        <section class="login-box">
          <div class="login-head">
            <span class="mono" style="font-weight:700">CPA Billing</span>
            <span class="tag">${mode === 'api-key' ? 'API Key 会话' : '管理 Token'}</span>
          </div>
          <div class="login-body">
            <div class="seg" style="width:100%;margin-bottom:16px">
              <button type="button" data-mode="api-key" class="${mode === 'api-key' ? 'active' : ''}" style="flex:1">API Key</button>
              <button type="button" data-mode="management" class="${mode === 'management' ? 'active' : ''}" style="flex:1">管理 Token</button>
            </div>
            <div id="login-err" class="notice err" style="display:none"></div>
            <form id="login-form">
              <div class="field">
                <label>${mode === 'api-key' ? 'API Key' : '管理 Token'}</label>
                <div style="display:flex;gap:6px">
                  <input id="login-secret" class="input" type="password" autocomplete="current-password" autofocus required placeholder="${mode === 'api-key' ? 'sk-cpa-...' : '输入管理 Token'}">
                  <button type="button" id="toggle-vis" class="btn">显示</button>
                </div>
              </div>
              <button id="login-submit" type="submit" class="btn primary" style="width:100%;height:36px">登录</button>
            </form>
            <div class="muted" style="margin-top:16px;padding-top:12px;border-top:1px solid var(--rule);font-size:12px">
              首次注册请私聊 Telegram Bot 执行 <span class="mono">/register</span>。登录后按权限显示可用功能。
            </div>
          </div>
        </section>
      </main>`
    app.querySelectorAll('[data-mode]').forEach((b) => {
      b.onclick = () => { mode = b.dataset.mode; draw() }
    })
    const inp = document.getElementById('login-secret')
    document.getElementById('toggle-vis').onclick = () => {
      inp.type = inp.type === 'password' ? 'text' : 'password'
    }
    document.getElementById('login-form').onsubmit = async (e) => {
      e.preventDefault()
      const btn = document.getElementById('login-submit')
      const errEl = document.getElementById('login-err')
      errEl.style.display = 'none'
      btn.disabled = true
      try {
        const res = mode === 'api-key'
          ? await api('/auth/api-key/login', { body: { api_key: inp.value }, allowUnauthorized: true })
          : await api('/auth/admin/login', { body: { management_token: inp.value }, allowUnauthorized: true })
        state.csrf = res.csrf_token || ''
        window.location.assign(res.read_only ? '/requests' : '/')
      } catch (exc) {
        errEl.textContent = exc.message
        errEl.style.display = 'block'
      } finally {
        btn.disabled = false
      }
    }
  }
  draw()
}

function renderShell(activePath, title) {
  const s = state.session || {}
  const ro = Boolean(s.read_only)
  const nav = [
    { title: '账务总览', to: '/', show: !ro },
    { title: '历史请求', to: '/requests', show: true },
    { title: '全站状态', to: '/status', show: true },
    { title: '上游账号', to: '/accounts', show: true },
    { title: '用量排行', to: '/rankings', show: !ro },
    { title: '费用规则', to: '/pricing', show: !ro },
    { title: '我的 API Key', to: '/keys', show: !ro },
  ].filter((i) => i.show)

  const adminNav = s.is_admin ? [
    { title: '系统管理', to: '/admin' },
    { title: '全部请求', to: '/admin/requests' },
  ] : []

  document.title = `${title} · CPA Billing`
  const app = document.getElementById('app')
  app.innerHTML = `
    <div class="shell">
      <aside id="sidebar" class="sidebar ${state.drawerOpen ? 'open' : ''}">
        <div class="brand">
          <div class="brand-mark">CPA</div>
          <div>
            <div class="brand-title">CPA Billing</div>
            <div class="brand-sub">分摊账本与用量监测</div>
          </div>
        </div>
        <nav class="nav-list">
          ${nav.map((i) => `<a class="nav-link ${activePath === i.to ? 'active' : ''}" data-nav="${i.to}">${esc(i.title)}</a>`).join('')}
          ${adminNav.length ? `<div class="nav-group">管理</div>` + adminNav.map((i) => `<a class="nav-link ${activePath === i.to ? 'active' : ''}" data-nav="${i.to}">${esc(i.title)}</a>`).join('') : ''}
        </nav>
        <div class="sidebar-foot">
          <div id="pulse-indicator" class="pulse-row"><span class="dot"></span><span>状态检查中</span></div>
          <div class="user-row">
            <span class="user-name" title="${esc(s.name)}">${esc(s.name || '-')}</span>
            <button id="logout-btn" type="button" class="btn sm">退出</button>
          </div>
        </div>
      </aside>
      <div class="workspace">
        <header class="topbar-mobile">
          <button id="menu-btn" type="button" class="btn sm">菜单</button>
          <strong>${esc(title)}</strong>
          <span class="muted" style="font-size:12px">${esc(s.name || '')}</span>
        </header>
        <main id="view-root" class="content"></main>
      </div>
    </div>`

  app.querySelectorAll('[data-nav]').forEach((a) => {
    a.onclick = (e) => {
      e.preventDefault()
      state.drawerOpen = false
      navigate(a.dataset.nav)
    }
  })
  const mb = document.getElementById('menu-btn')
  if (mb) mb.onclick = () => {
    state.drawerOpen = !state.drawerOpen
    document.getElementById('sidebar').classList.toggle('open', state.drawerOpen)
  }
  document.getElementById('logout-btn').onclick = async () => {
    try { await api('/auth/logout', { method: 'POST' }) } catch {}
    window.location.assign('/login')
  }
  if (state.pulse) loadPulse()
  return document.getElementById('view-root')
}

function routeView() {
  const p = window.location.pathname
  const ro = Boolean(state.session?.read_only)
  if (ro && p !== '/requests' && p !== '/status' && p !== '/accounts') {
    navigate('/requests')
    return
  }
  if (p.startsWith('/admin') && !state.session?.is_admin) {
    navigate('/')
    return
  }
  if (p === '/') return viewDashboard()
  if (p === '/requests') return viewRequests(false)
  if (p === '/admin/requests') return viewRequests(true)
  if (p === '/status') return viewSiteStatus()
  if (p === '/accounts') return viewAccounts()
  if (p === '/rankings') return viewRankings()
  if (p === '/pricing') return viewPricing()
  if (p === '/keys') return viewKeys()
  if (p === '/admin') {
    const root = renderShell('/admin', '系统管理')
    return adminRenderer(root)
  }
  const um = p.match(/^\/users\/(\d+)$/)
  if (um) return viewUserDetail(um[1])
  navigate('/')
}

// 1. Dashboard
async function viewDashboard() {
  const root = renderShell('/', '账务总览')
  let cycle = new URLSearchParams(window.location.search).get('cycle') || ''

  const load = async () => {
    root.innerHTML = `<div class="muted">加载账务数据...</div>`
    try {
      const data = await api(`/api/dashboard${toQuery({ cycle })}`)
      if (!cycle && data.cycle?.name) cycle = data.cycle.name
      const t = data.totals || {}
      const c = data.cycle
      const isUp = data.billing_model === 'upstream_channels'

      root.innerHTML = `
        <div class="page-head">
          <div>
            <h1 class="page-title">月度成本分摊</h1>
            <div class="page-sub">${c ? `${esc(c.start)} 至 ${esc(c.end)} · 状态 ${esc(c.status)}` : '尚未创建账期'}</div>
          </div>
          <div class="actions">
            ${data.cycles?.length ? `
              <select id="dash-cycle" class="select">
                ${data.cycles.map((it) => `<option value="${esc(it.name)}" ${it.name === cycle ? 'selected' : ''}>${esc(it.name)} (${esc(it.status)})</option>`).join('')}
              </select>` : ''}
            <button id="dash-refresh" type="button" class="btn">刷新</button>
          </div>
        </div>
        ${!c ? `<div class="notice">尚未创建账期，请管理员在「系统管理」中创建。</div>` : `
          ${c.waiver ? `<div class="notice warn"><strong>数据质量说明：</strong>${esc(c.waiver)}</div>` : ''}
          ${c.unpriced_events ? `<div class="notice warn">当前账期仍有 ${num(c.unpriced_events)} 条未计价请求，金额为实时估算。</div>` : ''}
          <div class="rail">
            <div class="rail-cell"><div class="rail-label">请求</div><div class="rail-val mono">${num(t.requests)}</div></div>
            <div class="rail-cell"><div class="rail-label">Tokens</div><div class="rail-val mono">${compactNum(t.tokens)}</div></div>
            <div class="rail-cell"><div class="rail-label">实际等效成本</div><div class="rail-val mono">${money(t.actual)}</div></div>
            <div class="rail-cell"><div class="rail-label">梯度计费用量</div><div class="rail-val mono">${money(t.billed)}</div></div>
            <div class="rail-cell"><div class="rail-label">${isUp ? 'OAuth 固定成本' : '资源池固定成本'}</div><div class="rail-val mono">${money(t.fixed_cost, '¥')}</div></div>
            ${isUp ? `<div class="rail-cell"><div class="rail-label">API key 动态成本</div><div class="rail-val mono">${money(t.dynamic_cost, '¥')}</div></div>` : ''}
            <div class="rail-cell"><div class="rail-label">未绑定 Key 计费</div><div class="rail-val mono">${money(t.metered_amount, '¥')}</div></div>
            <div class="rail-cell"><div class="rail-label">成员分摊</div><div class="rail-val mono">${money(t.member_amount, '¥')}</div></div>
            <div class="rail-cell"><div class="rail-label">全局费率</div><div class="rail-val mono">${t.global_rate ? `¥${esc(t.global_rate)}/$` : '-'}</div></div>
          </div>

          ${data.group_totals?.length ? `
          <section class="sheet">
            <div class="sheet-head"><div><h2 class="sheet-title">分组结算进度</h2><div class="sheet-sub">各上游分组按独立成本与梯度分摊后汇总</div></div><strong class="mono">合计 ${money(t.amount, '¥')}</strong></div>
            <div class="sheet-body flush">
              <table>
                <thead><tr><th>分组</th><th class="num">OAuth 摊销</th><th class="num">API key 动态</th><th class="num">未绑定抵扣</th><th class="num">成员剩余</th><th class="num">成员已分摊</th></tr></thead>
                <tbody>${data.group_totals.map((g) => `
                  <tr><td>${esc(g.group)}</td><td class="num">${money(g.fixed_cost, '¥')}</td><td class="num">${money(g.dynamic_cost, '¥')}</td><td class="num">${money(g.metered_amount, '¥')}</td><td class="num">${money(g.residual_cost, '¥')}</td><td class="num">${money(g.member_amount, '¥')}</td></tr>`).join('')}
                </tbody>
              </table>
            </div>
          </section>` : ''}

          ${data.upstream_costs?.length ? `
          <section class="sheet">
            <div class="sheet-head"><div><h2 class="sheet-title">上游渠道成本</h2><div class="sheet-sub">OAuth 按订阅周期摊入；API key 按消耗费率实时计入</div></div></div>
            <div class="sheet-body flush">
              <table>
                <thead><tr><th>账号</th><th>分组</th><th>类型</th><th class="num">请求</th><th class="num">等效消耗</th><th class="num">成本参数</th><th class="num">成本</th></tr></thead>
                <tbody>${data.upstream_costs.map((u) => `
                  <tr><td>${esc(u.account_name)}</td><td>${esc(u.group_name || '-')}</td><td><span class="tag">${u.auth_type === 'api_key' ? 'API key' : 'OAuth'}</span></td><td class="num">${num(u.requests)}</td><td class="num">${money(u.actual)}</td><td class="num">${u.auth_type === 'api_key' ? `${esc(u.rate)} ¥/$` : money(u.fixed_cost, '¥')}</td><td class="num">${money(u.amount, '¥')}</td></tr>`).join('')}
                </tbody>
              </table>
            </div>
          </section>` : ''}

          ${data.metered_keys?.length ? `
          <section class="sheet">
            <div class="sheet-head"><div><h2 class="sheet-title">未绑定按量 Key</h2><div class="sheet-sub">金额 = 本地等效成本 USD × 倍率</div></div></div>
            <div class="sheet-body flush">
              <table>
                <thead><tr><th>Key</th><th>资源池</th><th class="num">请求</th><th class="num">Tokens</th><th class="num">等效成本</th><th class="num">倍率</th><th class="num">预估付费</th></tr></thead>
                <tbody>${data.metered_keys.map((m) => `
                  <tr><td class="mono">${esc(m.name || m.masked)}</td><td>${esc(m.pool)}</td><td class="num">${num(m.requests)}</td><td class="num">${compactNum(m.tokens)}</td><td class="num">${money(m.actual)}</td><td class="num">${esc(m.multiplier)}x</td><td class="num">${money(m.amount, '¥')}</td></tr>`).join('')}
                </tbody>
              </table>
            </div>
          </section>` : ''}

          <section class="sheet">
            <div class="sheet-head"><div><h2 class="sheet-title">用户排行与账单</h2><div class="sheet-sub">按 Telegram 用户聚合全部有效 Key</div></div></div>
            <div class="sheet-body flush">
              <table>
                <thead><tr><th>#</th><th>用户</th><th class="num">请求</th><th class="num">Tokens</th><th class="num">实际等效</th><th class="num">人工补录</th><th class="num">梯度计费</th><th class="num">应付</th><th class="num">个人费率</th><th class="num">Keys</th></tr></thead>
                <tbody>${(data.rows || []).map((r, i) => `
                  <tr class="${r.telegram_user_id ? 'clickable' : ''}" data-uid="${r.telegram_user_id || ''}">
                    <td class="mono muted">${i + 1}</td>
                    <td>${r.telegram_user_id ? `<a>${esc(r.name)}</a>` : `<span class="muted">${esc(r.name)}</span>`}</td>
                    <td class="num">${num(r.requests)}</td><td class="num">${compactNum(r.tokens)}</td>
                    <td class="num">${money(r.actual)}</td><td class="num">${money(r.manual_actual)}</td>
                    <td class="num">${money(r.billed)}</td><td class="num"><strong>${money(r.amount, '¥')}</strong></td>
                    <td class="num">${r.user_rate ? `¥${esc(r.user_rate)}` : '-'}</td><td class="num">${num(r.key_count)}</td>
                  </tr>`).join('')}
                </tbody>
              </table>
            </div>
          </section>

          <section class="sheet">
            <div class="sheet-head"><div><h2 class="sheet-title">模型等效成本</h2><div class="sheet-sub">当前账期 Top 20 模型</div></div></div>
            <div class="sheet-body">
              ${renderBarChart(data.models || [], (m) => m.model, (m) => Number(String(m.cost).replaceAll(',', '')), (v) => `$${v.toFixed(4)}`)}
            </div>
          </section>
        `}`

      const sel = document.getElementById('dash-cycle')
      if (sel) sel.onchange = () => { cycle = sel.value; load() }
      document.getElementById('dash-refresh').onclick = load
      root.querySelectorAll('tr[data-uid]').forEach((tr) => {
        if (tr.dataset.uid) tr.onclick = () => navigate(`/users/${tr.dataset.uid}${toQuery({ cycle: c?.name })}`)
      })
    } catch (exc) {
      root.innerHTML = `<div class="notice err">${esc(exc.message)}</div>`
    }
  }
  load()
}

// 2. Requests (User & Admin)
async function viewRequests(isAdminScope) {
  const globalScope = isAdminScope || Boolean(state.session?.management_session)
  const root = renderShell(isAdminScope ? '/admin/requests' : '/requests', isAdminScope ? '全部请求' : '历史请求')
  const base = globalScope ? '/api/admin/usage' : '/api/me/usage'
  const filters = {
    range: 'today', cycle: '', start: '', end: '', model: '', tier: '', provider: '', status: 'all',
    key_id: '', failure_code: '', min_tokens: '', max_tokens: '', min_cost: '', max_cost: '',
    min_latency: '', max_latency: '', min_ttft: '', max_ttft: '', min_tps: '', max_tps: '',
    long_context: '', q: '', sort: 'time_desc', page: 1, page_size: 50,
  }
  let opts = { models: [], tiers: [], providers: [], failure_codes: [], keys: [] }
  let cycles = []

  const loadOpts = async () => {
    try {
      const [o, d] = await Promise.all([
        api(`${base}/filter-options`),
        state.session?.read_only ? Promise.resolve({ cycles: [] }) : api('/api/dashboard').catch(() => ({ cycles: [] })),
      ])
      opts = o
      cycles = d.cycles || []
      if (!filters.cycle && cycles.length) filters.cycle = cycles[0].name
    } catch {}
  }

  const loadEvents = async () => {
    const bodyEl = document.getElementById('req-results')
    if (bodyEl) bodyEl.innerHTML = `<div class="muted" style="padding:16px">查询中...</div>`
    try {
      const res = await api(`${base}/events${toQuery({
        ...filters,
        model: filters.model ? [filters.model] : [],
      })}`)
      const sum = res.summary || {}
      const pg = res.pagination || {}
      document.getElementById('req-rail').innerHTML = `
        <div class="rail-cell"><div class="rail-label">筛选请求</div><div class="rail-val mono">${num(sum.requests)}</div></div>
        <div class="rail-cell"><div class="rail-label">Input Tokens</div><div class="rail-val mono">${compactNum(sum.input_tokens)}</div></div>
        <div class="rail-cell"><div class="rail-label">Output Tokens</div><div class="rail-val mono">${compactNum(sum.output_tokens)}</div></div>
        <div class="rail-cell"><div class="rail-label">等效成本</div><div class="rail-val mono">${money(sum.cost)}</div></div>
        <div class="rail-cell"><div class="rail-label">失败</div><div class="rail-val mono">${num(sum.failed)}</div></div>
        <div class="rail-cell"><div class="rail-label">未计价</div><div class="rail-val mono">${num(sum.unpriced)}</div></div>`

      document.getElementById('req-results').innerHTML = `
        <div class="sheet-body flush">
          <table>
            <thead>
              <tr>
                <th>时间</th><th>Key</th>${globalScope ? '<th>归属</th>' : ''}<th>上游渠道</th><th>模型</th>
                <th>Tier</th><th class="num">Input</th><th class="num">缓存读</th><th class="num">Output</th>
                <th class="num">TPS</th><th class="num">TTFT</th><th class="num">延迟</th><th class="num">成本</th><th>状态</th>
              </tr>
            </thead>
            <tbody>
              ${(res.items || []).map((it, idx) => `
                <tr class="clickable" data-ev="${idx}">
                  <td class="mono">${esc(dateTime(it.occurred_at))}</td>
                  <td class="mono">${esc(it.key?.name || it.key?.masked || '-')}</td>
                  ${globalScope ? `<td>${esc(it.owner?.name || '未绑定')}</td>` : ''}
                  <td>${esc(it.channel?.name || '-')}</td>
                  <td class="mono">${esc(it.resolved_model || it.model)}</td>
                  <td><span class="tag">${esc(it.service_tier)}</span></td>
                  <td class="num">${num(it.tokens?.input)}</td>
                  <td class="num">${num(it.tokens?.cache_read)}</td>
                  <td class="num">${num(it.tokens?.output)}</td>
                  <td class="num">${it.tps ?? '-'}</td>
                  <td class="num">${durationMs(it.ttft_ms)}</td>
                  <td class="num">${durationMs(it.latency_ms)}</td>
                  <td class="num">${it.cost ? money(it.cost) : '-'}</td>
                  <td><span class="tag ${it.failed ? 'err' : 'ok'}">${it.failed ? `失败 ${it.status_code || ''}` : '成功'}</span></td>
                </tr>`).join('') || `<tr><td colspan="${globalScope ? 14 : 13}" class="muted" style="text-align:center;padding:24px">无匹配请求</td></tr>`}
            </tbody>
          </table>
        </div>
        <div class="sheet-head">
          <span class="muted">第 ${pg.page || 1} / ${pg.total_pages || 1} 页（共 ${num(pg.total)} 条）</span>
          <div class="actions">
            <button id="pg-prev" type="button" class="btn sm" ${(pg.page || 1) <= 1 ? 'disabled' : ''}>上一页</button>
            <button id="pg-next" type="button" class="btn sm" ${(pg.page || 1) >= (pg.total_pages || 1) ? 'disabled' : ''}>下一页</button>
          </div>
        </div>`

      document.querySelectorAll('tr[data-ev]').forEach((tr) => {
        tr.onclick = () => {
          const item = res.items[Number(tr.dataset.ev)]
          openModal({
            title: `请求详情 · ${item.request_id || item.id}`,
            bodyHTML: `<pre class="mono" style="white-space:pre-wrap;font-size:12px;margin:0">${esc(JSON.stringify(item, null, 2))}</pre>`,
          })
        }
      })
      document.getElementById('pg-prev').onclick = () => { if (filters.page > 1) { filters.page--; loadEvents() } }
      document.getElementById('pg-next').onclick = () => { if (filters.page < (pg.total_pages || 1)) { filters.page++; loadEvents() } }
    } catch (exc) {
      document.getElementById('req-results').innerHTML = `<div class="notice err" style="margin:12px">${esc(exc.message)}</div>`
    }
  }

  const fillOptsUI = () => {
    const setSel = (selName, allLabel, list, fmt) => {
      const el = root.querySelector(`select[data-f="${selName}"]`)
      if (!el) return
      const cur = filters[selName]
      el.innerHTML = `<option value="">${allLabel}</option>` + list.map((x) => {
        const v = fmt ? fmt(x).v : x
        const l = fmt ? fmt(x).l : x
        return `<option value="${esc(v)}" ${String(cur) === String(v) ? 'selected' : ''}>${esc(l)}</option>`
      }).join('')
    }
    setSel('model', '全部模型', opts.models || [])
    setSel('tier', '全部 Tier', opts.tiers || [])
    setSel('provider', '全部 Provider', opts.providers || [])
    setSel('key_id', '全部 Key', opts.keys || [], (k) => ({ v: k.id, l: k.name || k.masked }))
    const trEl = document.getElementById('req-tr')
    if (trEl && cycles.length) {
      trEl.innerHTML = timeRangeHTML(filters, cycles)
      bindTimeRange(trEl, filters, () => { filters.page = 1; drawFrame() })
    }
  }

  const drawFrame = () => {
    root.innerHTML = `
      <div class="page-head">
        <div>
          <h1 class="page-title">${isAdminScope ? '全部请求明细' : '历史请求'}</h1>
          <div class="page-sub">直查 CPAMP 原始事件流并按对应账期价格实时核算</div>
        </div>
        <div class="actions">
          <div id="req-tr">${timeRangeHTML(filters, cycles)}</div>
          <button id="req-refresh" type="button" class="btn">刷新</button>
        </div>
      </div>
      <div id="req-rail" class="rail"></div>
      <section class="sheet">
        <div class="filter-grid">
          <input class="input" data-f="q" placeholder="搜索 Request ID / 模型" value="${esc(filters.q)}">
          <select class="select" data-f="model"><option value="">全部模型</option>${opts.models.map((m) => `<option value="${esc(m)}" ${filters.model === m ? 'selected' : ''}>${esc(m)}</option>`).join('')}</select>
          <select class="select" data-f="tier"><option value="">全部 Tier</option>${opts.tiers.map((t) => `<option value="${esc(t)}" ${filters.tier === t ? 'selected' : ''}>${esc(t)}</option>`).join('')}</select>
          <select class="select" data-f="provider"><option value="">全部 Provider</option>${opts.providers.map((p) => `<option value="${esc(p)}" ${filters.provider === p ? 'selected' : ''}>${esc(p)}</option>`).join('')}</select>
          <select class="select" data-f="status">
            ${[['all', '全部状态'], ['success', '成功'], ['failed_200', '失败 200'], ['failed_other', '其他失败'], ['priced', '已计价'], ['unpriced', '未计价']].map(([v, l]) => `<option value="${v}" ${filters.status === v ? 'selected' : ''}>${l}</option>`).join('')}
          </select>
          <select class="select" data-f="key_id"><option value="">全部 Key</option>${opts.keys.map((k) => `<option value="${k.id}" ${String(filters.key_id) === String(k.id) ? 'selected' : ''}>${esc(k.name || k.masked)}</option>`).join('')}</select>
          <select class="select" data-f="long_context"><option value="">全部上下文</option><option value="true" ${filters.long_context === 'true' ? 'selected' : ''}>长上下文</option><option value="false" ${filters.long_context === 'false' ? 'selected' : ''}>普通上下文</option></select>
          <select class="select" data-f="sort">
            ${[['time_desc', '时间新→旧'], ['time_asc', '时间旧→新'], ['tokens_desc', 'Tokens 高→低'], ['cost_desc', '成本高→低'], ['latency_desc', '延迟高→低'], ['ttft_desc', 'TTFT 高→低'], ['tps_desc', 'TPS 高→低']].map(([v, l]) => `<option value="${v}" ${filters.sort === v ? 'selected' : ''}>${l}</option>`).join('')}
          </select>
          <input class="input" data-f="min_cost" placeholder="最小成本 USD" value="${esc(filters.min_cost)}">
          <input class="input" data-f="min_latency" placeholder="最小延迟 ms" value="${esc(filters.min_latency)}">
          <div class="actions"><button id="req-apply" type="button" class="btn primary">筛选</button><button id="req-reset" type="button" class="btn">重置</button></div>
        </div>
        <div id="req-results"></div>
      </section>`

    bindTimeRange(document.getElementById('req-tr'), filters, () => { filters.page = 1; drawFrame() })
    root.querySelectorAll('[data-f]').forEach((el) => {
      el.addEventListener('change', () => { filters[el.dataset.f] = el.value })
      if (el.tagName === 'INPUT') {
        el.addEventListener('keyup', (e) => { if (e.key === 'Enter') { filters.page = 1; loadEvents() } })
      }
    })
    document.getElementById('req-apply').onclick = () => { filters.page = 1; loadEvents() }
    document.getElementById('req-refresh').onclick = loadEvents
    document.getElementById('req-reset').onclick = () => {
      Object.assign(filters, {
        model: '', tier: '', provider: '', status: 'all', key_id: '', long_context: '',
        q: '', min_cost: '', min_latency: '', sort: 'time_desc', page: 1,
      })
      drawFrame()
    }
    loadEvents()
  }
  drawFrame()
  loadOpts().then(fillOptsUI)
}

// 3. Site Status
async function viewSiteStatus() {
  const root = renderShell('/status', '全站状态')
  const tr = { range: 'today', cycle: '', start: '', end: '' }
  let cycles = []
  if (!state.session?.read_only) {
    try { cycles = (await api('/api/dashboard')).cycles || [] } catch {}
  }

  const load = async () => {
    root.innerHTML = `<div class="muted">加载全站状态...</div>`
    try {
      const data = await api(`/api/site/status${toQuery(tr)}`)
      const sum = data.overview?.summary || {}
      const sh = data.overview?.service_health || {}
      const rt = data.realtime || {}
      const blocks = sh.block_details || []
      const models = rt.current_usage?.models || []
      const accts = rt.current_usage?.upstream_accounts || []

      root.innerHTML = `
        <div class="page-head">
          <div>
            <h1 class="page-title">全站运行状态</h1>
            <div class="page-sub">更新于 ${esc(dateTime(data.generated_at))} · CPA ${data.cpa?.reachable ? `在线 (${data.cpa.latency_ms}ms)` : '不可达'}</div>
          </div>
          <div class="actions">
            <div id="st-tr">${timeRangeHTML(tr, cycles)}</div>
            <button id="st-refresh" type="button" class="btn">刷新</button>
          </div>
        </div>
        <div class="rail">
          <div class="rail-cell"><div class="rail-label">请求</div><div class="rail-val mono">${num(sum.request_count)}</div></div>
          <div class="rail-cell"><div class="rail-label">Tokens</div><div class="rail-val mono">${compactNum(sum.token_count)}</div></div>
          <div class="rail-cell"><div class="rail-label">RPM / TPM</div><div class="rail-val mono">${sum.rpm ?? '-'} / ${compactNum(sum.tpm)}</div></div>
          <div class="rail-cell"><div class="rail-label">等效成本</div><div class="rail-val mono">${money(sum.total_cost)}</div></div>
          <div class="rail-cell"><div class="rail-label">成功率</div><div class="rail-val mono">${sh.success_rate != null ? `${sh.success_rate}%` : '-'}</div></div>
        </div>

        <section class="sheet">
          <div class="sheet-head"><div><h2 class="sheet-title">48 时段可用性</h2><div class="sheet-sub">成功 ${num(sh.total_success)} / 失败 ${num(sh.total_failure)}</div></div></div>
          <div class="sheet-body">
            <div class="health-strip">
              ${blocks.map((b) => {
                const cls = b.rate < 0 ? '' : b.rate >= 99 ? 'ok' : b.rate >= 90 ? 'warn' : 'err'
                return `<div class="health-block ${cls}" title="${esc(dateTime(b.start_time))} 成功 ${b.success} 失败 ${b.failure}"></div>`
              }).join('')}
            </div>
          </div>
        </section>

        <div class="grid-2">
          <section class="sheet">
            <div class="sheet-head"><h2 class="sheet-title">Token 吞吐率</h2></div>
            <div class="sheet-body">${renderLineChart(rt.token_velocity || [], [{ name: 'Tokens/min', color: '#145348', get: (r) => r.tokens_per_minute }])}</div>
          </section>
          <section class="sheet">
            <div class="sheet-head"><h2 class="sheet-title">响应延迟 P50 / P95</h2></div>
            <div class="sheet-body">${renderLineChart(rt.response_level || [], [
              { name: 'TTFT P50', color: '#145348', get: (r) => r.ttft_p50_ms },
              { name: 'Latency P50', color: '#A85519', get: (r) => r.latency_p50_ms },
              { name: 'Latency P95', color: '#B42318', get: (r) => r.latency_p95_ms },
            ], 'ms')}</div>
          </section>
        </div>

        <div class="grid-2">
          <section class="sheet">
            <div class="sheet-head"><h2 class="sheet-title">模型分布</h2></div>
            <div class="sheet-body flush">
              <table>
                <thead><tr><th>模型</th><th class="num">请求</th><th class="num">Tokens</th><th class="num">成本</th><th class="num">占比</th></tr></thead>
                <tbody>${models.slice(0, 12).map((m) => `<tr><td class="mono">${esc(m.label)}</td><td class="num">${num(m.requests)}</td><td class="num">${compactNum(m.tokens)}</td><td class="num">${money(m.cost)}</td><td class="num">${m.share}%</td></tr>`).join('') || '<tr><td colspan="5" class="muted">暂无数据</td></tr>'}</tbody>
              </table>
            </div>
          </section>
          <section class="sheet">
            <div class="sheet-head"><h2 class="sheet-title">上游账号分布</h2></div>
            <div class="sheet-body flush">
              <table>
                <thead><tr><th>账号</th><th class="num">请求</th><th class="num">Tokens</th><th class="num">成本</th><th class="num">占比</th></tr></thead>
                <tbody>${accts.slice(0, 12).map((a) => `<tr><td>${esc(a.label)}</td><td class="num">${num(a.requests)}</td><td class="num">${compactNum(a.tokens)}</td><td class="num">${money(a.cost)}</td><td class="num">${a.share}%</td></tr>`).join('') || '<tr><td colspan="5" class="muted">暂无数据</td></tr>'}</tbody>
              </table>
            </div>
          </section>
        </div>`

      bindTimeRange(document.getElementById('st-tr'), tr, load)
      document.getElementById('st-refresh').onclick = load
    } catch (exc) {
      root.innerHTML = `<div class="notice err">${esc(exc.message)}</div>`
    }
  }
  load()
}

// 4. Accounts
async function viewAccounts() {
  const root = renderShell('/accounts', '上游账号')
  const ro = Boolean(state.session?.read_only)

  const renderData = (data) => {
    const insp = data.inspection || {}
    const accounts = data.accounts || []
    root.innerHTML = `
      <div class="page-head">
        <div>
          <h1 class="page-title">上游账号与配额</h1>
          <div class="page-sub">额度窗口来自 CPA 实时读取；窗口消耗由本地按 CPAMP 事件核算</div>
        </div>
        <div class="actions">
          ${!ro ? `<button id="acct-refresh-all" type="button" class="btn primary">刷新全部额度</button>` : ''}
        </div>
      </div>
      <div class="rail">
        <div class="rail-cell"><div class="rail-label">上游账号</div><div class="rail-val mono">${num(insp.total)}</div></div>
        <div class="rail-cell"><div class="rail-label">额度正常</div><div class="rail-val mono">${num(insp.normal)}</div></div>
        <div class="rail-cell"><div class="rail-label">达到限制</div><div class="rail-val mono">${num(insp.limit_reached)}</div></div>
        <div class="rail-cell"><div class="rail-label">认证异常</div><div class="rail-val mono">${num(insp.unauthorized_401_402)}</div></div>
        <div class="rail-cell"><div class="rail-label">其他失败</div><div class="rail-val mono">${num(insp.other_failed)}</div></div>
        <div class="rail-cell"><div class="rail-label">缓存完成</div><div class="rail-val mono">${num(insp.cached)}</div></div>
      </div>
      <div class="acct-grid">
        ${accounts.map((a) => `
          <section class="sheet" style="margin-bottom:0">
            <div class="sheet-head">
              <div style="min-width:0">
                <div class="sheet-title" style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${esc(a.name)}</div>
                <div class="sheet-sub mono">${esc(a.provider || a.type || '-')} · ${a.plan_type ? esc(a.plan_type) : a.auth_type}</div>
              </div>
              <div class="actions">
                <span class="tag ${a.disabled ? 'err' : a.quota_status === 'completed' ? 'ok' : 'warn'}">${a.disabled ? '已停用' : esc(a.cpa_status)}</span>
                ${!ro && a.can_refresh ? `<button type="button" class="btn sm" data-refresh-acct="${esc(a.id)}">刷新</button>` : ''}
              </div>
            </div>
            <div class="sheet-body">
              <div style="display:flex;justify-content:space-between;font-size:12px;margin-bottom:10px" class="muted">
                <span>累计 ${num(a.usage?.requests)} 次 · ${compactNum(a.usage?.total_tokens)} tok</span>
                <span class="mono">${money(a.usage?.cost)}</span>
              </div>
              ${a.reset_credits_available != null ? `<div style="font-size:12px;margin-bottom:8px">可用主动重置次数：<strong class="mono">${a.reset_credits_available}</strong></div>` : ''}
              ${a.quota_error ? `<div class="notice warn" style="margin-bottom:8px">${esc(a.quota_error)}</div>` : ''}
              ${(a.quota || []).map((q) => {
                const pct = Number(q.used_percent || 0)
                const cls = q.limit_reached || pct >= 95 ? 'err' : pct >= 80 ? 'warn' : ''
                const est = q.available_estimate
                const estTxt = est?.status === 'estimated'
                  ? `余 ${money(est.available_cost_lower)}${est.available_cost_upper ? `–${money(est.available_cost_upper)}` : '+'}`
                  : ''
                return `
                  <div style="margin-bottom:10px">
                    <div style="display:flex;justify-content:space-between;font-size:12px">
                      <span>${esc(q.label)}</span>
                      <span class="mono">${q.used_percent != null ? `${Number(q.used_percent).toFixed(1)}%` : '-'}</span>
                    </div>
                    <div class="bar-track"><div class="bar-fill ${cls}" style="width:${Math.min(100, Math.max(0, pct))}%"></div></div>
                    <div style="display:flex;justify-content:space-between;font-size:11px;margin-top:3px" class="muted">
                      <span>窗口 ${q.window_usage_cost ? money(q.window_usage_cost) : '-'} ${estTxt ? `(${esc(estTxt)})` : ''}</span>
                      <span>${q.reset_at ? `重置 ${esc(dateTime(q.reset_at))}` : ''}</span>
                    </div>
                  </div>`
              }).join('') || `<div class="muted" style="font-size:12px">${a.auth_type === 'api_key' ? 'API key 渠道按用量计费' : '暂无额度窗口数据'}</div>`}
            </div>
          </section>`).join('')}
      </div>`

    const btnAll = document.getElementById('acct-refresh-all')
    if (btnAll) btnAll.onclick = () => refresh([])
    root.querySelectorAll('[data-refresh-acct]').forEach((b) => {
      b.onclick = () => refresh([b.dataset.refreshAcct])
    })
  }

  const refresh = async (ids) => {
    try {
      notify('正在刷新上游额度...', 'warn')
      const res = await api('/api/site/accounts/refresh', { body: { account_ids: ids } })
      notify(`已读取 ${res.accepted} 个账号${res.rejected?.length ? `，${res.rejected.length} 个失败` : ''}`, res.rejected?.length ? 'warn' : 'ok')
      renderData(res)
    } catch (exc) {
      notify(exc.message, 'err')
    }
  }

  try {
    root.innerHTML = `<div class="muted">读取上游账号中...</div>`
    renderData(await api('/api/site/accounts'))
  } catch (exc) {
    root.innerHTML = `<div class="notice err">${esc(exc.message)}</div>`
  }
}

// 5. Rankings
async function viewRankings() {
  const root = renderShell('/rankings', '用量排行')
  const tr = { range: 'today', cycle: '', start: '', end: '', sort: 'cost' }
  let cycles = []
  try { cycles = (await api('/api/dashboard')).cycles || [] } catch {}

  const load = async () => {
    root.innerHTML = `<div class="muted">加载排行...</div>`
    try {
      const data = await api(`/api/rankings${toQuery(tr)}`)
      const tot = data.totals || {}
      const rows = data.rows || []
      const valFn = {
        cost: (r) => Number(String(r.cost || 0).replaceAll(',', '')),
        tokens: (r) => Number(r.tokens || 0),
        requests: (r) => Number(r.requests || 0),
        failures: (r) => Number(r.failed || 0),
      }[tr.sort]
      const fmtFn = {
        cost: (v) => `$${v.toFixed(4)}`,
        tokens: compactNum,
        requests: num,
        failures: num,
      }[tr.sort]

      root.innerHTML = `
        <div class="page-head">
          <div>
            <h1 class="page-title">用量排行</h1>
            <div class="page-sub">${data.range?.start ? `${esc(dateTime(data.range.start))} 至 ${esc(dateTime(data.range.end))}` : '全历史统计'}</div>
          </div>
          <div class="actions">
            <select id="rk-sort" class="select">
              ${[['cost', '等效成本'], ['tokens', 'Tokens'], ['requests', '请求数'], ['failures', '失败数']].map(([v, l]) => `<option value="${v}" ${tr.sort === v ? 'selected' : ''}>${l}</option>`).join('')}
            </select>
            <div id="rk-tr">${timeRangeHTML(tr, cycles)}</div>
            <button id="rk-refresh" type="button" class="btn">刷新</button>
          </div>
        </div>
        <div class="rail">
          <div class="rail-cell"><div class="rail-label">请求</div><div class="rail-val mono">${num(tot.requests)}</div></div>
          <div class="rail-cell"><div class="rail-label">Tokens</div><div class="rail-val mono">${compactNum(tot.tokens)}</div></div>
          <div class="rail-cell"><div class="rail-label">等效成本</div><div class="rail-val mono">${money(tot.cost)}</div></div>
          <div class="rail-cell"><div class="rail-label">失败</div><div class="rail-val mono">${num(tot.failed)}</div></div>
        </div>
        <section class="sheet">
          <div class="sheet-head"><h2 class="sheet-title">Top 12 分布</h2></div>
          <div class="sheet-body">${renderBarChart(rows.slice(0, 12), (r) => r.name, valFn, fmtFn)}</div>
        </section>
        <section class="sheet">
          <div class="sheet-body flush">
            <table>
              <thead><tr><th>#</th><th>用户 / Key</th><th class="num">请求</th><th class="num">Tokens</th><th class="num">等效成本</th><th class="num">失败</th><th class="num">成功率</th><th class="num">长上下文</th><th class="num">Keys</th></tr></thead>
              <tbody>${rows.map((r, i) => `
                <tr>
                  <td class="mono muted">${i + 1}</td>
                  <td>${esc(r.name)}</td>
                  <td class="num">${num(r.requests)}</td>
                  <td class="num">${compactNum(r.tokens)}</td>
                  <td class="num">${money(r.cost)}</td>
                  <td class="num">${num(r.failed)}</td>
                  <td class="num">${r.success_rate != null ? `${r.success_rate}%` : '-'}</td>
                  <td class="num">${num(r.long_context)}</td>
                  <td class="num">${num(r.key_count)}</td>
                </tr>`).join('')}
              </tbody>
            </table>
          </div>
        </section>`
      bindTimeRange(document.getElementById('rk-tr'), tr, load)
      document.getElementById('rk-sort').onchange = (e) => { tr.sort = e.target.value; load() }
      document.getElementById('rk-refresh').onclick = load
    } catch (exc) {
      root.innerHTML = `<div class="notice err">${esc(exc.message)}</div>`
    }
  }
  load()
}

// 6. Pricing
async function viewPricing() {
  const root = renderShell('/pricing', '费用规则')
  let cycle = ''
  let tier = 'default'
  let search = ''
  let data = null

  const draw = () => {
    const models = (data?.models || []).filter((m) => !search || m.model.toLowerCase().includes(search.toLowerCase()))
    const rows = []
    for (const m of models) {
      const bands = (m.context_tiers || []).filter((b) => b.service_tier === tier)
      const thresholds = [0, ...bands.map((b) => b.threshold_tokens)]
      thresholds.forEach((th, idx) => {
        const src = idx === 0 ? (m[tier] || m.default) : bands[idx - 1]
        const rate = (f) => {
          const val = src?.[f]?.usd_per_million ?? m.default?.[f]?.usd_per_million
          return val != null ? money(val) : '-'
        }
        const nextTh = thresholds[idx + 1]
        rows.push({
          model: m.model,
          input: rate('input'), cr: rate('cache_read'), cc: rate('cache_creation'), output: rate('output'),
          mult: m.multiplier && m.multiplier !== '1' ? `${esc(m.multiplier)}x` : '1x',
          range: `${idx === 0 ? '0' : '> ' + num(th)} — ${nextTh ? '≤ ' + num(nextTh) : '∞'}`,
        })
      })
    }

    root.innerHTML = `
      <div class="page-head">
        <div>
          <h1 class="page-title">费用规则与单价</h1>
          <div class="page-sub">${data?.selected_version ? `${esc(data.selected_version.name)} · ${esc(data.selected_version.source)}` : ''}</div>
        </div>
        <div class="actions">
          ${data?.billing?.cycles?.length ? `
            <select id="pr-cycle" class="select">
              ${data.billing.cycles.map((c) => `<option value="${esc(c.name)}" ${c.name === cycle ? 'selected' : ''}>${esc(c.name)} (${esc(c.status)})</option>`).join('')}
            </select>` : ''}
          <button id="pr-refresh" type="button" class="btn">刷新</button>
        </div>
      </div>

      <div class="grid-2">
        <section class="sheet">
          <div class="sheet-head"><div><h2 class="sheet-title">梯度计费规则</h2><div class="sheet-sub">${esc(data?.billing?.cycle?.gradient_rule || '默认规则')}</div></div></div>
          <div class="sheet-body flush">
            <table>
              <thead><tr><th>等效成本区间 USD</th><th class="num">倍率</th></tr></thead>
              <tbody>${(data?.billing?.tiers || []).map((t) => `<tr><td class="mono">${esc(t.left_usd)} — ${esc(t.right_usd ?? '∞')}</td><td class="num">${esc(t.multiplier)}x</td></tr>`).join('')}</tbody>
            </table>
          </div>
        </section>
        <section class="sheet">
          <div class="sheet-head"><div><h2 class="sheet-title">渠道成本快照</h2><div class="sheet-sub">${esc(data?.billing?.cycle?.name || '')}</div></div></div>
          <div class="sheet-body flush">
            <table>
              <thead><tr><th>上游账号</th><th>分组</th><th>类型</th><th class="num">参数</th><th class="num">当前成本</th></tr></thead>
              <tbody>${(data?.billing?.upstream_costs || []).map((u) => `<tr><td>${esc(u.account_name)}</td><td>${esc(u.group_name || '-')}</td><td>${u.auth_type === 'api_key' ? 'API key' : 'OAuth'}</td><td class="num">${u.auth_type === 'api_key' ? `${esc(u.rate)} ¥/$` : money(u.fixed_cost, '¥')}</td><td class="num">${money(u.amount, '¥')}</td></tr>`).join('') || '<tr><td colspan="5" class="muted">暂无快照</td></tr>'}</tbody>
            </table>
          </div>
        </section>
      </div>

      <section class="sheet">
        <div class="sheet-head">
          <div><h2 class="sheet-title">模型价格（USD / 1M Tokens）</h2></div>
          <div class="actions">
            <div class="seg">
              ${[['default', 'Default'], ['priority', 'Priority'], ['flex', 'Flex']].map(([v, l]) => `<button type="button" data-tier="${v}" class="${tier === v ? 'active' : ''}">${l}</button>`).join('')}
            </div>
            <input id="pr-search" class="input" placeholder="搜索模型..." value="${esc(search)}">
          </div>
        </div>
        <div class="sheet-body flush">
          <table>
            <thead><tr><th>模型</th><th class="num">Input</th><th class="num">Cache Read</th><th class="num">Cache Create</th><th class="num">Output</th><th class="num">倍率</th><th class="num">上下文区间</th></tr></thead>
            <tbody>${rows.slice(0, 200).map((r) => `<tr><td class="mono">${esc(r.model)}</td><td class="num">${r.input}</td><td class="num">${r.cr}</td><td class="num">${r.cc}</td><td class="num">${r.output}</td><td class="num">${r.mult}</td><td class="num">${esc(r.range)}</td></tr>`).join('')}</tbody>
          </table>
        </div>
      </section>`

    const sel = document.getElementById('pr-cycle')
    if (sel) sel.onchange = () => { cycle = sel.value; load() }
    document.getElementById('pr-refresh').onclick = load
    root.querySelectorAll('[data-tier]').forEach((b) => { b.onclick = () => { tier = b.dataset.tier; draw() } })
    const sInp = document.getElementById('pr-search')
    sInp.oninput = () => { search = sInp.value; draw(); document.getElementById('pr-search').focus() }
  }

  const load = async () => {
    root.innerHTML = `<div class="muted">加载价格规则...</div>`
    try {
      data = await api(`/api/pricing${toQuery({ cycle })}`)
      if (!cycle && data.billing?.cycle?.name) cycle = data.billing.cycle.name
      draw()
    } catch (exc) {
      root.innerHTML = `<div class="notice err">${esc(exc.message)}</div>`
    }
  }
  load()
}

// 7. Keys
async function viewKeys() {
  const isMgmt = Boolean(state.session?.management_session)
  const root = renderShell('/keys', isMgmt ? '全部 API Key' : '我的 API Key')

  const load = async () => {
    root.innerHTML = `<div class="muted">加载 API Keys...</div>`
    try {
      let keys = []
      if (isMgmt) {
        const snap = await api('/api/admin/snapshot')
        keys = snap.admin?.keys || []
      } else {
        keys = (await api('/api/me/keys')).keys || []
      }
      root.innerHTML = `
        <div class="page-head">
          <div>
            <h1 class="page-title">${isMgmt ? '全部 API Key' : '我的 API Key'}</h1>
            <div class="page-sub">${isMgmt ? '全站 Key 只读视图，完整 Key 永不回显' : '新增、重命名、重置与吊销（完整 Key 仅创建/重置时显示一次）'}</div>
          </div>
          <div class="actions">
            ${!isMgmt ? `<button id="key-add" type="button" class="btn primary">新增 Key</button>` : ''}
            <button id="key-refresh" type="button" class="btn">刷新</button>
          </div>
        </div>
        <section class="sheet">
          <div class="sheet-body flush">
            <table>
              <thead><tr><th>ID</th><th>API Key</th><th>名称</th>${isMgmt ? '<th>归属</th>' : ''}<th>状态</th><th>创建时间</th><th>吊销时间</th>${!isMgmt ? '<th class="num">操作</th>' : ''}</tr></thead>
              <tbody>
                ${keys.map((k) => `
                  <tr>
                    <td class="mono">${k.id}</td>
                    <td class="mono">${esc(k.masked)}</td>
                    <td>${esc(k.name || '-')}</td>
                    ${isMgmt ? `<td>${esc(k.owner || '-')}</td>` : ''}
                    <td><span class="tag ${k.status === 'active' ? 'ok' : ''}">${esc(k.status)}</span></td>
                    <td class="mono">${esc(dateTime(k.created_at))}</td>
                    <td class="mono">${esc(dateTime(k.revoked_at))}</td>
                    ${!isMgmt ? `
                      <td class="num">
                        <button type="button" class="btn sm" data-rename="${k.id}" data-cur="${esc(k.name || '')}">改名</button>
                        ${k.status === 'active' ? `
                          <button type="button" class="btn sm" data-act="reset" data-id="${k.id}" data-mask="${esc(k.masked)}">重置</button>
                          <button type="button" class="btn sm danger" data-act="revoke" data-id="${k.id}" data-mask="${esc(k.masked)}">吊销</button>
                        ` : ''}
                      </td>` : ''}
                  </tr>`).join('') || '<tr><td colspan="7" class="muted">暂无 API Key</td></tr>'}
              </tbody>
            </table>
          </div>
        </section>`

      document.getElementById('key-refresh').onclick = load
      const addBtn = document.getElementById('key-add')
      if (addBtn) addBtn.onclick = () => openKeyAction('add', null, '')
      root.querySelectorAll('[data-rename]').forEach((b) => {
        b.onclick = () => {
          openModal({
            title: '修改 Key 名称',
            bodyHTML: `<div class="field"><label>名称</label><input id="rn-inp" class="input" maxlength="120" value="${esc(b.dataset.cur)}"></div>`,
            footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="rn-save" class="btn primary">保存</button>`,
            onMount: () => {
              document.getElementById('rn-save').onclick = async () => {
                try {
                  await api(`/api/me/keys/${b.dataset.rename}`, { method: 'PATCH', body: { name: document.getElementById('rn-inp').value } })
                  closeModal(); notify('名称已更新'); load()
                } catch (exc) { notify(exc.message, 'err') }
              }
            },
          })
        }
      })
      root.querySelectorAll('[data-act]').forEach((b) => {
        b.onclick = () => openKeyAction(b.dataset.act, Number(b.dataset.id), b.dataset.mask)
      })
    } catch (exc) {
      root.innerHTML = `<div class="notice err">${esc(exc.message)}</div>`
    }
  }

  const openKeyAction = (action, targetID, mask) => {
    const label = action === 'add' ? '新增 API Key' : action === 'reset' ? `重置 ${mask}` : `吊销 ${mask}`
    openModal({
      title: label,
      bodyHTML: `
        ${action === 'revoke' ? `<div class="notice err">吊销后该 Key 立即失效，若为当前登录 Key 将退出登录。</div>` : ''}
        <div class="field"><label>重新输入任一当前有效 API Key 进行验证</label><input id="ka-cur" class="input" type="password" autocomplete="current-password"></div>`,
      footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="ka-go" class="btn ${action === 'revoke' ? 'danger' : 'primary'}">确认执行</button>`,
      onMount: () => {
        document.getElementById('ka-go').onclick = async () => {
          try {
            const res = await api('/api/me/keys/actions', {
              body: { action, current_api_key: document.getElementById('ka-cur').value, target_key_id: targetID },
            })
            if (res.csrf_token) state.csrf = res.csrf_token
            closeModal()
            if (res.new_api_key) {
              openModal({
                title: action === 'reset' ? 'Key 已重置' : 'Key 已创建',
                bodyHTML: `
                  <div class="notice warn">请立即保存完整 API Key，关闭后将不再显示。</div>
                  <div class="key-box">${esc(res.new_api_key)}</div>`,
                footerHTML: `<button type="button" id="cp-key" class="btn">复制</button><button type="button" class="btn primary" data-close>我已保存</button>`,
                onMount: () => {
                  document.getElementById('cp-key').onclick = () => {
                    navigator.clipboard?.writeText(res.new_api_key)
                    notify('已复制到剪贴板')
                  }
                },
              })
            } else {
              notify('API Key 已吊销')
            }
            if (res.session_ended) { window.location.assign('/login'); return }
            load()
          } catch (exc) { notify(exc.message, 'err') }
        }
      },
    })
  }
  load()
}

// 8. User Detail
async function viewUserDetail(uid) {
  const root = renderShell('/', '用户用量')
  let cycle = new URLSearchParams(window.location.search).get('cycle') || ''

  const load = async () => {
    root.innerHTML = `<div class="muted">加载用户账单...</div>`
    try {
      const data = await api(`/api/users/${uid}/summary${toQuery({ cycle })}`)
      if (!cycle && data.cycle?.name) cycle = data.cycle.name
      const st = data.statement
      const sum = data.summary || {}
      root.innerHTML = `
        <div class="page-head">
          <div>
            <h1 class="page-title">${data.username ? `@${esc(data.username)}` : `Telegram ${esc(uid)}`}</h1>
            <div class="page-sub">${esc(`${data.first_name || ''} ${data.last_name || ''}`.trim() || '用户账期聚合')}</div>
          </div>
          <div class="actions">
            <button id="u-back" type="button" class="btn">返回</button>
            ${data.cycles?.length ? `
              <select id="u-cycle" class="select">${data.cycles.map((c) => `<option value="${esc(c.name)}" ${c.name === cycle ? 'selected' : ''}>${esc(c.name)} (${esc(c.status)})</option>`).join('')}</select>` : ''}
            <button id="u-refresh" type="button" class="btn">刷新</button>
          </div>
        </div>
        <div class="rail">
          <div class="rail-cell"><div class="rail-label">请求</div><div class="rail-val mono">${num(sum.requests)}</div></div>
          <div class="rail-cell"><div class="rail-label">Tokens</div><div class="rail-val mono">${compactNum(sum.tokens)}</div></div>
          <div class="rail-cell"><div class="rail-label">请求等效</div><div class="rail-val mono">${money(sum.cost)}</div></div>
          <div class="rail-cell"><div class="rail-label">成功率</div><div class="rail-val mono">${esc(sum.success_rate)}</div></div>
          <div class="rail-cell"><div class="rail-label">长上下文</div><div class="rail-val mono">${num(sum.long_context)}</div></div>
        </div>
        ${st ? `
          <div class="rail">
            <div class="rail-cell"><div class="rail-label">总实际等效</div><div class="rail-val mono">${money(st.actual)}</div></div>
            <div class="rail-cell"><div class="rail-label">人工补录</div><div class="rail-val mono">${money(st.manual_actual)}</div></div>
            <div class="rail-cell"><div class="rail-label">梯度计费</div><div class="rail-val mono">${money(st.billed)}</div></div>
            <div class="rail-cell"><div class="rail-label">${st.live ? '当前预估应付' : '已冻结应付'}</div><div class="rail-val mono">${money(st.amount, '¥')}</div></div>
          </div>` : ''}
        <div class="grid-2">
          <section class="sheet">
            <div class="sheet-head"><h2 class="sheet-title">模型聚合</h2></div>
            <div class="sheet-body flush">
              <table>
                <thead><tr><th>模型</th><th class="num">请求</th><th class="num">Tokens</th><th class="num">成本</th></tr></thead>
                <tbody>${(data.models || []).map((m) => `<tr><td class="mono">${esc(m.model)}</td><td class="num">${num(m.requests)}</td><td class="num">${compactNum(m.tokens)}</td><td class="num">${money(m.cost)}</td></tr>`).join('') || '<tr><td colspan="4" class="muted">暂无数据</td></tr>'}</tbody>
              </table>
            </div>
          </section>
          <section class="sheet">
            <div class="sheet-head"><h2 class="sheet-title">Service Tier</h2></div>
            <div class="sheet-body flush">
              <table>
                <thead><tr><th>Tier</th><th class="num">请求</th><th class="num">成本</th></tr></thead>
                <tbody>${(data.tiers || []).map((t) => `<tr><td><span class="tag">${esc(t.tier)}</span></td><td class="num">${num(t.requests)}</td><td class="num">${money(t.cost)}</td></tr>`).join('') || '<tr><td colspan="3" class="muted">暂无数据</td></tr>'}</tbody>
              </table>
            </div>
          </section>
        </div>`

      document.getElementById('u-back').onclick = () => window.history.back()
      const sel = document.getElementById('u-cycle')
      if (sel) sel.onchange = () => { cycle = sel.value; load() }
      document.getElementById('u-refresh').onclick = load
    } catch (exc) {
      root.innerHTML = `<div class="notice err">${esc(exc.message)}</div>`
    }
  }
  load()
}
