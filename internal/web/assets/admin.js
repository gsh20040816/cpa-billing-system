import { api, closeModal, dateTime, esc, money, notify, num, openModal } from './core.js'

export function renderAdmin(root) {
  let tab = 'overview'
  let snap = null

  const mutate = async (path, body, okMsg, method = 'POST', btn = null, busyText = '处理中...') => {
    const origText = btn ? btn.textContent : ''
    if (btn) {
      btn.disabled = true
      btn.textContent = busyText
    }
    try {
      const res = await api(path, { body, method })
      notify(okMsg)
      await load()
      return res || true
    } catch (exc) {
      notify(exc.message, 'err')
      return null
    } finally {
      if (btn && btn.isConnected) {
        btn.disabled = false
        btn.textContent = origText
      }
    }
  }

  const draw = () => {
    const rec = snap.reconciliation || {}
    const adm = snap.admin || {}
    const accts = (snap.accounts?.accounts || []).filter((a) => !a.disabled)
    const acctConfigs = adm.account_configs || []
    const cfgFor = (id) => acctConfigs.find((c) => c.account_id === id)
    const isAPIKey = (a) => ['api_key', 'api-key', 'apikey', 'key'].includes(String(a.auth_type || '').toLowerCase())
    const cfgSummary = (a) => {
      const c = cfgFor(a.id)
      if (!c) return '未配置'
      if (isAPIKey(a)) return `${c.rate || '-'} ¥/USD · ${c.group_name || '-'}`
      return `${c.subscription_mode === 'recurring' ? '循环' : '一次性'} ${c.period_cost ? money(c.period_cost, '¥') : '-'} · ${c.group_name || '-'}`
    }
    const openCycles = (adm.cycles || []).filter((c) => c.status !== 'closed')
    const regUsers = (adm.users || []).filter((u) => u.registered)
    const activeGrads = (adm.gradients || []).filter((g) => g.active)
    const activePools = (adm.pools || []).filter((p) => p.active)

    root.innerHTML = `
      <div class="page-head">
        <div>
          <h1 class="page-title">系统管理</h1>
          <div class="page-sub">账期结算、上游分组与账号计费、价格规则与调账</div>
        </div>
        <div class="actions">
          <button id="adm-sync-keys" type="button" class="btn">同步 CPA Keys</button>
          <button id="adm-refresh" type="button" class="btn">刷新</button>
        </div>
      </div>

      <div class="rail">
        <div class="rail-cell"><div class="rail-label">CPAMP 事件</div><div class="rail-val mono">${num(rec.cpamp_events)}</div></div>
        <div class="rail-cell"><div class="rail-label">已聚合</div><div class="rail-val mono">${num(rec.raw_events)}</div></div>
        <div class="rail-cell"><div class="rail-label">已计价</div><div class="rail-val mono">${num(rec.rated_events)}</div></div>
        <div class="rail-cell"><div class="rail-label">待同步</div><div class="rail-val mono">${num(rec.sync_backlog)}</div></div>
        <div class="rail-cell"><div class="rail-label">未计价</div><div class="rail-val mono">${num(rec.unpriced_events)}</div></div>
        <div class="rail-cell"><div class="rail-label">24h 等效</div><div class="rail-val mono">${money(snap.usage?.recent_cost)}</div></div>
      </div>

      <div class="tabs">
        ${[
          ['overview', '运行概览'],
          ['cycles', '账期'],
          ['identity', '用户与 Keys'],
          ['rules', '计费规则'],
          ['adjustments', '调整与归属'],
        ].map(([k, l]) => `<button type="button" data-tab="${k}" class="${tab === k ? 'active' : ''}">${l}</button>`).join('')}
      </div>

      <div id="adm-panel"></div>`

    root.querySelectorAll('[data-tab]').forEach((b) => { b.onclick = () => { tab = b.dataset.tab; draw() } })
    document.getElementById('adm-refresh').onclick = load
    document.getElementById('adm-sync-keys').onclick = (e) => mutate('/api/admin/cpa-keys/sync', {}, '已同步 CPA 当前 Keys', 'POST', e.currentTarget, '同步中...')

    const panel = document.getElementById('adm-panel')

    if (tab === 'overview') {
      panel.innerHTML = `
        <div class="notice ${rec.ok ? '' : 'warn'}">
          对账状态：<strong>${rec.ok ? '正常' : '异常'}</strong> ·
          可结算：<strong>${rec.settlement_ready ? '是' : '否'}</strong> ·
          最近同步：${esc(dateTime(rec.last_sync_at))}
        </div>
        <section class="sheet">
          <div class="sheet-head"><h2 class="sheet-title">同步检查点</h2></div>
          <div class="sheet-body flush">
            <table>
              <thead><tr><th>Source</th><th class="num">Last Event ID</th><th class="num">Backlog</th><th>上次成功</th><th>错误</th></tr></thead>
              <tbody>${(adm.sync || []).map((s) => `<tr><td class="mono">${esc(s.source)}</td><td class="num">${num(s.last_event_id)}</td><td class="num">${num(s.backlog)}</td><td class="mono">${esc(s.last_success_at)}</td><td class="muted">${esc(s.last_error || '-')}</td></tr>`).join('')}</tbody>
            </table>
          </div>
        </section>
        <section class="sheet">
          <div class="sheet-head"><h2 class="sheet-title">上游 Codex 主动重置额度</h2></div>
          <div class="sheet-body flush">
            <table>
              <thead><tr><th>账号</th><th>CPA 状态</th><th class="num">可用次数</th><th class="num">操作</th></tr></thead>
              <tbody>${accts.filter((a) => a.reset_credits?.length).map((a) => `
                <tr>
                  <td>${esc(a.name)}</td>
                  <td><span class="tag ${a.quota_reset_guard?.weekly_exhausted ? 'warn' : ''}">${esc(a.cpa_status)}</span></td>
                  <td class="num">${num(a.reset_credits_available)}</td>
                  <td class="num"><button type="button" class="btn sm danger" data-reset-q="${esc(a.id)}">主动重置</button></td>
                </tr>`).join('') || '<tr><td colspan="4" class="muted">暂无带主动重置次数的 Codex 账号</td></tr>'}
              </tbody>
            </table>
          </div>
        </section>`
      panel.querySelectorAll('[data-reset-q]').forEach((b) => {
        b.onclick = () => {
          const acct = accts.find((a) => a.id === b.dataset.resetQ)
          const extra = acct?.quota_reset_guard?.weekly_exhausted !== true
          openModal({
            title: `主动重置 ${acct.name}`,
            bodyHTML: `
              <div class="notice warn">此操作将消耗 1 个官方 Reset Credit。${extra ? '当前周额度未标记耗尽，需完成三次确认。' : ''}</div>
              <div class="field"><label>重置原因</label><input id="rq-reason" class="input" required></div>
              <label style="display:flex;gap:8px;align-items:center;margin-bottom:8px"><input id="rq-c1" type="checkbox"> 确认消耗 1 次主动重置额度</label>
              ${extra ? `<label style="display:flex;gap:8px;align-items:center"><input id="rq-c2" type="checkbox"> 确认当前周额度尚未耗尽仍强行重置</label>` : ''}`,
            footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="rq-go" class="btn danger">执行重置</button>`,
            onMount: () => {
              document.getElementById('rq-go').onclick = async () => {
                if (!document.getElementById('rq-c1').checked) return notify('请勾选确认', 'warn')
                if (extra && !document.getElementById('rq-c2').checked) return notify('请勾选第三次确认', 'warn')
                const r = await mutate(`/api/admin/accounts/${encodeURIComponent(acct.id)}/reset-upstream-quota`, {
                  reason: document.getElementById('rq-reason').value,
                  confirmations: extra ? 3 : 2,
                }, '已完成主动重置')
                if (r) closeModal()
              }
            },
          })
        }
      })
    }

    if (tab === 'cycles') {
      panel.innerHTML = `
        <section class="sheet">
          <div class="sheet-head">
            <div><h2 class="sheet-title">计费账期</h2><div class="sheet-sub">创建前请先在「计费规则」中完成各上游账号配置</div></div>
            <button id="cy-new" type="button" class="btn primary">创建账期</button>
          </div>
          <div class="sheet-body flush">
            <table>
              <thead><tr><th>名称</th><th>起止时间</th><th>状态</th><th>价格版本</th><th>梯度规则</th><th class="num">OAuth 固定成本</th><th class="num">操作</th></tr></thead>
              <tbody>${(adm.cycles || []).map((c) => `
                <tr>
                  <td class="mono"><strong>${esc(c.name)}</strong></td>
                  <td class="mono">${esc(c.start)} ~ ${esc(c.end)}</td>
                  <td><span class="tag ${c.status === 'closed' ? '' : c.status === 'preview' ? 'ok' : 'warn'}">${esc(c.status)}</span></td>
                  <td class="mono">${esc(c.pricing_version || '-')}</td>
                  <td>${esc(c.gradient_rule || '-')}</td>
                  <td class="num">${money(c.fixed_cost, '¥')}</td>
                  <td class="num">
                    ${c.status !== 'closed' ? `
                      <button type="button" class="btn sm" data-cy-cfg="${esc(c.name)}">重冻结配置</button>
                      <button type="button" class="btn sm" data-cy-prev="${esc(c.name)}">生成预览</button>
                      <button type="button" class="btn sm danger" data-cy-close="${esc(c.name)}">关闭冻结</button>
                    ` : '<span class="muted">已冻结</span>'}
                  </td>
                </tr>`).join('')}
              </tbody>
            </table>
          </div>
        </section>`

      document.getElementById('cy-new').onclick = () => openModal({
        title: '创建账期',
        bodyHTML: `
          <div class="field"><label>名称（如 2026-12）</label><input id="cn-name" class="input" placeholder="cycle6"></div>
          <div class="grid-2" style="margin-bottom:0">
            <div class="field"><label>开始时间</label><input id="cn-start" class="input" type="datetime-local"></div>
            <div class="field"><label>结束时间</label><input id="cn-end" class="input" type="datetime-local"></div>
          </div>
          <div class="field"><label>数据质量说明（可选）</label><input id="cn-waiver" class="input"></div>
          <div class="muted" style="font-size:12px">将按以下 ${accts.length} 个有效上游账号当前配置自动冻结成本：</div>
          <ul style="font-size:12px;padding-left:18px">${accts.map((a) => `<li>${esc(a.name)} — ${esc(cfgSummary(a))}</li>`).join('')}</ul>`,
        footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="cn-go" class="btn primary">创建</button>`,
        onMount: () => {
          document.getElementById('cn-go').onclick = async () => {
            const r = await mutate('/api/admin/cycles', {
              name: document.getElementById('cn-name').value,
              start: document.getElementById('cn-start').value,
              end: document.getElementById('cn-end').value,
              fixed_cost: '0',
              upstream_costs: accts.map((a) => ({ account_id: a.id })),
              waiver: document.getElementById('cn-waiver').value || null,
            }, '账期已创建')
            if (r) closeModal()
          }
        },
      })

      panel.querySelectorAll('[data-cy-prev]').forEach((b) => {
        b.onclick = () => mutate(`/api/admin/cycles/${encodeURIComponent(b.dataset.cyPrev)}/preview`, {}, '预览快照已更新')
      })
      panel.querySelectorAll('[data-cy-cfg]').forEach((b) => {
        b.onclick = () => openModal({
          title: `重新冻结配置 · ${b.dataset.cyCfg}`,
          bodyHTML: `<div class="field"><label>修改原因</label><input id="cc-rsn" class="input" required></div>`,
          footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="cc-go" class="btn primary">重新冻结</button>`,
          onMount: () => {
            document.getElementById('cc-go').onclick = async () => {
              const r = await mutate(`/api/admin/cycles/${encodeURIComponent(b.dataset.cyCfg)}/configuration`, {
                reason: document.getElementById('cc-rsn').value,
                upstream_costs: accts.map((a) => ({ account_id: a.id })),
              }, '账期已按当前账号配置重新冻结', 'PUT')
              if (r) closeModal()
            }
          },
        })
      })
      panel.querySelectorAll('[data-cy-close]').forEach((b) => {
        const cy = (adm.cycles || []).find((x) => x.name === b.dataset.cyClose)
        b.onclick = () => openModal({
          title: `关闭并冻结账期 ${cy.name}`,
          bodyHTML: `
            <div class="notice err">关闭后账单将永久冻结，无法再重算或调账。</div>
            <label style="display:flex;gap:8px;align-items:center;margin-bottom:8px"><input id="cl-1" type="checkbox"> 确认永久冻结此账期</label>
            ${cy.waiver ? `<label style="display:flex;gap:8px;align-items:center"><input id="cl-2" type="checkbox"> 已确认数据质量说明：${esc(cy.waiver)}</label>` : ''}`,
          footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="cl-go" class="btn danger">确认关闭</button>`,
          onMount: () => {
            document.getElementById('cl-go').onclick = async () => {
              const r = await mutate(`/api/admin/cycles/${encodeURIComponent(cy.name)}/close`, {
                confirm_close: document.getElementById('cl-1').checked,
                confirm_waiver: cy.waiver ? Boolean(document.getElementById('cl-2')?.checked) : false,
              }, '账期已关闭并冻结')
              if (r) closeModal()
            }
          },
        })
      })
    }

    if (tab === 'identity') {
      panel.innerHTML = `
        <section class="sheet">
          <div class="sheet-head"><h2 class="sheet-title">Telegram 用户 (${(adm.users || []).length})</h2></div>
          <div class="sheet-body flush">
            <table>
              <thead><tr><th>ID</th><th>名称</th><th>已注册</th><th>有效 Key</th><th>管理权限</th><th class="num">操作</th></tr></thead>
              <tbody>${(adm.users || []).map((u) => `
                <tr>
                  <td class="mono">${u.id}</td><td>${esc(u.name)}</td>
                  <td>${u.registered ? '是' : '否'}</td><td class="mono">${u.active_keys}</td>
                  <td><span class="tag ${u.is_admin ? 'ok' : ''}">${u.is_admin ? (u.configured_admin ? '配置管理员' : '管理员') : '普通'}</span></td>
                  <td class="num">${!u.configured_admin ? `<button type="button" class="btn sm" data-uadm="${u.id}" data-cur="${u.is_admin ? '1' : '0'}">${u.is_admin ? '撤销管理' : '设为管理'}</button>` : ''}</td>
                </tr>`).join('')}
              </tbody>
            </table>
          </div>
        </section>
        <section class="sheet">
          <div class="sheet-head"><h2 class="sheet-title">API Keys (${(adm.keys || []).length})</h2></div>
          <div class="sheet-body flush">
            <table>
              <thead><tr><th>ID</th><th>掩码</th><th>名称</th><th>状态</th><th>归属</th><th class="num">按量倍率</th><th class="num">操作</th></tr></thead>
              <tbody>${(adm.keys || []).map((k) => `
                <tr>
                  <td class="mono">${k.id}</td><td class="mono">${esc(k.masked)}</td><td>${esc(k.name || '-')}</td>
                  <td><span class="tag ${k.status === 'active' ? 'ok' : ''}">${esc(k.status)}</span></td>
                  <td>${esc(k.owner)}</td>
                  <td class="num">${k.billing_multiplier ? `${esc(k.billing_multiplier)}x` : '-'}</td>
                  <td class="num">${k.billing_profile_editable ? `<button type="button" class="btn sm" data-kprof="${k.id}">设置名称/倍率</button>` : ''}</td>
                </tr>`).join('')}
              </tbody>
            </table>
          </div>
        </section>`

      panel.querySelectorAll('[data-uadm]').forEach((b) => {
        b.onclick = () => {
          const targetAdm = b.dataset.cur !== '1'
          openModal({
            title: targetAdm ? '授予管理员权限' : '撤销管理员权限',
            bodyHTML: `<div class="field"><label>变更原因</label><input id="ua-rsn" class="input" required></div>`,
            footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="ua-go" class="btn primary">确认</button>`,
            onMount: () => {
              document.getElementById('ua-go').onclick = async () => {
                const r = await mutate(`/api/admin/users/${b.dataset.uadm}/admin`, {
                  is_admin: targetAdm, reason: document.getElementById('ua-rsn').value,
                }, '权限已更新', 'PATCH')
                if (r) closeModal()
              }
            },
          })
        }
      })
      panel.querySelectorAll('[data-kprof]').forEach((b) => {
        const k = (adm.keys || []).find((x) => String(x.id) === b.dataset.kprof)
        b.onclick = () => openModal({
          title: `未绑定 Key 配置 · ${k.masked}`,
          bodyHTML: `
            <div class="field"><label>显示名称</label><input id="kp-name" class="input" value="${esc(k.name || '')}"></div>
            <div class="field"><label>按量倍率（留空则不计费）</label><input id="kp-mult" class="input" value="${esc(k.billing_multiplier || '')}" placeholder="例如 1.5"></div>
            <div class="field"><label>修改原因</label><input id="kp-rsn" class="input"></div>`,
          footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="kp-go" class="btn primary">保存</button>`,
          onMount: () => {
            document.getElementById('kp-go').onclick = async () => {
              const r = await mutate(`/api/admin/keys/${k.id}/billing-profile`, {
                name: document.getElementById('kp-name').value || null,
                multiplier: document.getElementById('kp-mult').value || null,
                reason: document.getElementById('kp-rsn').value || null,
              }, 'Key 配置已更新', 'PATCH')
              if (r) closeModal()
            }
          },
        })
      })
    }

    if (tab === 'rules') {
      panel.innerHTML = `
        <section class="sheet">
          <div class="sheet-head"><h2 class="sheet-title">上游账号计费配置</h2></div>
          <div class="sheet-body flush">
            <table>
              <thead><tr><th>账号</th><th>类型</th><th>当前分组与参数</th><th class="num">操作</th></tr></thead>
              <tbody>${accts.map((a) => `
                <tr>
                  <td>${esc(a.name)}</td><td>${isAPIKey(a) ? 'API key' : 'OAuth'}</td><td>${esc(cfgSummary(a))}</td>
                  <td class="num"><button type="button" class="btn sm" data-acfg="${esc(a.id)}">配置</button></td>
                </tr>`).join('')}
              </tbody>
            </table>
          </div>
        </section>

        <div class="grid-2">
          <section class="sheet">
            <div class="sheet-head"><h2 class="sheet-title">上游分组</h2><button id="grp-new" type="button" class="btn sm primary">新建分组</button></div>
            <div class="sheet-body flush">
              <table>
                <thead><tr><th>名称</th><th>梯度规则</th><th class="num">账号数</th><th class="num">操作</th></tr></thead>
                <tbody>${(adm.upstream_groups || []).map((g) => `
                  <tr>
                    <td>${esc(g.name)} ${g.is_default ? '<span class="tag">默认</span>' : ''}</td>
                    <td>${esc(g.gradient_rule || '-')}</td>
                    <td class="num">${g.account_count}</td>
                    <td class="num">
                      <button type="button" class="btn sm" data-grp-edit="${g.id}">编辑</button>
                      ${!g.is_default ? `<button type="button" class="btn sm danger" data-grp-del="${g.id}">删除</button>` : ''}
                    </td>
                  </tr>`).join('')}
                </tbody>
              </table>
            </div>
          </section>

          <section class="sheet">
            <div class="sheet-head"><h2 class="sheet-title">梯度规则</h2><button id="grad-new" type="button" class="btn sm primary">新建规则</button></div>
            <div class="sheet-body flush">
              <table>
                <thead><tr><th>名称</th><th>区间</th><th class="num">操作</th></tr></thead>
                <tbody>${activeGrads.map((g) => `
                  <tr>
                    <td>${esc(g.name)}</td>
                    <td class="mono">${(g.tiers || []).map((t) => `${t.left}-${t.right ?? '∞'}:${t.multiplier}x`).join(', ')}</td>
                    <td class="num">
                      <button type="button" class="btn sm" data-grad-edit="${g.id}">编辑</button>
                      <button type="button" class="btn sm danger" data-grad-del="${g.id}">删除</button>
                    </td>
                  </tr>`).join('')}
                </tbody>
              </table>
            </div>
          </section>
        </div>

        <section class="sheet">
          <div class="sheet-head">
            <div><h2 class="sheet-title">模型价格管理</h2><div class="sheet-sub">激活版本：${esc(adm.pricing_rules?.active_version?.name || '-')}</div></div>
            <div class="actions">
              <button id="pr-sync" type="button" class="btn">同步 CPAMP 价格</button>
              <button id="pr-mult" type="button" class="btn">设置模型倍率</button>
              <button id="pr-add" type="button" class="btn primary">手动覆盖/新增模型</button>
            </div>
          </div>
          <div class="sheet-body flush">
            <table>
              <thead><tr><th>模型</th><th class="num">Input/1M</th><th class="num">CacheRead/1M</th><th class="num">CacheCreate/1M</th><th class="num">Output/1M</th><th class="num">倍率</th><th class="num">操作</th></tr></thead>
              <tbody>${(adm.pricing_rules?.models || []).slice(0, 60).map((m) => `
                <tr>
                  <td class="mono">${esc(m.model)}</td>
                  <td class="num">${money(m.default?.input?.usd_per_million)}</td>
                  <td class="num">${money(m.default?.cache_read?.usd_per_million)}</td>
                  <td class="num">${money(m.default?.cache_creation?.usd_per_million)}</td>
                  <td class="num">${money(m.default?.output?.usd_per_million)}</td>
                  <td class="num">${m.multiplier && m.multiplier !== '1' ? `<span class="tag warn">${esc(m.multiplier)}x</span>` : '1x'}</td>
                  <td class="num">
                    <button type="button" class="btn sm" data-pr-mult="${esc(m.model)}">倍率</button>
                    <button type="button" class="btn sm" data-pr-edit="${esc(m.model)}">编辑</button>
                  </td>
                </tr>`).join('')}
              </tbody>
            </table>
          </div>
        </section>`

      panel.querySelectorAll('[data-acfg]').forEach((b) => {
        const a = accts.find((x) => x.id === b.dataset.acfg)
        const c = cfgFor(a.id)
        const isK = isAPIKey(a)
        b.onclick = () => openModal({
          title: `配置账号计费 · ${a.name}`,
          bodyHTML: `
            <div class="field"><label>所属分组</label><select id="ab-grp" class="select">${(adm.upstream_groups || []).map((g) => `<option value="${g.id}" ${c?.group_id === g.id ? 'selected' : ''}>${esc(g.name)}</option>`).join('')}</select></div>
            ${isK ? `
              <div class="field"><label>费率 (¥ / USD)</label><input id="ab-rate" class="input" value="${esc(c?.rate || '')}" placeholder="例如 0.15"></div>
            ` : `
              <div class="field"><label>订阅模式</label><select id="ab-mode" class="select"><option value="recurring" ${c?.subscription_mode !== 'one_time' ? 'selected' : ''}>循环订阅</option><option value="one_time" ${c?.subscription_mode === 'one_time' ? 'selected' : ''}>一次性</option></select></div>
              <div class="grid-2" style="margin-bottom:0">
                <div class="field"><label>周期开始</label><input id="ab-ps" class="input" type="datetime-local" value="${esc(c?.period_start ? c.period_start.slice(0, 16) : '')}"></div>
                <div class="field"><label>周期结束（可选）</label><input id="ab-pe" class="input" type="datetime-local" value="${esc(c?.period_end ? c.period_end.slice(0, 16) : '')}"></div>
              </div>
              <div class="grid-2" style="margin-bottom:0">
                <div class="field"><label>循环单位</label><select id="ab-unit" class="select"><option value="month" ${c?.recurring_unit !== 'day' ? 'selected' : ''}>月</option><option value="day" ${c?.recurring_unit === 'day' ? 'selected' : ''}>天</option></select></div>
                <div class="field"><label>周期成本 (¥)</label><input id="ab-cost" class="input" value="${esc(c?.period_cost || '')}" placeholder="540.00"></div>
              </div>
            `}
            <div class="field"><label>修改原因</label><input id="ab-rsn" class="input" required></div>`,
          footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="ab-go" class="btn primary">保存配置</button>`,
          onMount: () => {
            document.getElementById('ab-go').onclick = async () => {
              const body = { group_id: Number(document.getElementById('ab-grp').value), reason: document.getElementById('ab-rsn').value }
              if (isK) body.rate = document.getElementById('ab-rate').value
              else {
                body.subscription_mode = document.getElementById('ab-mode').value
                body.period_start = document.getElementById('ab-ps').value
                body.period_end = document.getElementById('ab-pe').value || null
                body.recurring_unit = body.subscription_mode === 'recurring' ? document.getElementById('ab-unit').value : null
                body.recurring_interval = body.subscription_mode === 'recurring' ? 1 : null
                body.period_cost = document.getElementById('ab-cost').value
              }
              const r = await mutate(`/api/admin/accounts/${encodeURIComponent(a.id)}/billing`, body, '账号计费已保存', 'PUT')
              if (r) closeModal()
            }
          },
        })
      })

      const openGroupDlg = (g = null) => openModal({
        title: g ? `编辑分组 ${g.name}` : '新建上游分组',
        bodyHTML: `
          <div class="field"><label>分组名</label><input id="gn-name" class="input" value="${esc(g?.name || '')}" ${g?.is_default ? 'disabled' : ''}></div>
          <div class="field"><label>梯度规则</label><select id="gn-grad" class="select">${activeGrads.map((gr) => `<option value="${gr.id}" ${g?.gradient_rule_id === gr.id ? 'selected' : ''}>${esc(gr.name)}</option>`).join('')}</select></div>
          <div class="field"><label>原因</label><input id="gn-rsn" class="input" required></div>`,
        footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="gn-go" class="btn primary">保存</button>`,
        onMount: () => {
          document.getElementById('gn-go').onclick = async () => {
            const path = g ? `/api/admin/upstream-groups/${g.id}` : '/api/admin/upstream-groups'
            const r = await mutate(path, {
              name: document.getElementById('gn-name').value,
              gradient_rule_id: Number(document.getElementById('gn-grad').value),
              reason: document.getElementById('gn-rsn').value,
            }, '上游分组已保存', g ? 'PUT' : 'POST')
            if (r) closeModal()
          }
        },
      })
      document.getElementById('grp-new').onclick = () => openGroupDlg(null)
      panel.querySelectorAll('[data-grp-edit]').forEach((b) => { b.onclick = () => openGroupDlg((adm.upstream_groups || []).find((g) => String(g.id) === b.dataset.grpEdit)) })
      panel.querySelectorAll('[data-grp-del]').forEach((b) => {
        b.onclick = () => openModal({
          title: '删除上游分组',
          bodyHTML: `<div class="field"><label>原因</label><input id="gd-rsn" class="input" required></div>`,
          footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="gd-go" class="btn danger">删除</button>`,
          onMount: () => {
            document.getElementById('gd-go').onclick = async () => {
              const r = await mutate(`/api/admin/upstream-groups/${b.dataset.grpDel}`, { reason: document.getElementById('gd-rsn').value }, '已删除分组', 'DELETE')
              if (r) closeModal()
            }
          },
        })
      })

      const openGradDlg = (g = null) => openModal({
        title: g ? `编辑梯度 ${g.name}` : '新建梯度规则',
        bodyHTML: `
          <div class="field"><label>名称</label><input id="gr-name" class="input" value="${esc(g?.name || '')}"></div>
          <div class="field"><label>Tiers JSON</label><textarea id="gr-tiers" class="textarea mono">${esc(JSON.stringify(g?.tiers || [{ left: 0, right: 300, multiplier: 1 }, { left: 300, right: null, multiplier: 0.8 }], null, 2))}</textarea></div>
          <div class="field"><label>原因</label><input id="gr-rsn" class="input" required></div>`,
        footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="gr-go" class="btn primary">保存</button>`,
        onMount: () => {
          document.getElementById('gr-go').onclick = async () => {
            let tiers
            try { tiers = JSON.parse(document.getElementById('gr-tiers').value) } catch { return notify('Tiers JSON 无效', 'err') }
            const path = g ? `/api/admin/gradient-rules/${g.id}` : '/api/admin/gradient-rules'
            const r = await mutate(path, { name: document.getElementById('gr-name').value, tiers, reason: document.getElementById('gr-rsn').value }, '梯度规则已保存', g ? 'PUT' : 'POST')
            if (r) closeModal()
          }
        },
      })
      document.getElementById('grad-new').onclick = () => openGradDlg(null)
      panel.querySelectorAll('[data-grad-edit]').forEach((b) => { b.onclick = () => openGradDlg(activeGrads.find((g) => String(g.id) === b.dataset.gradEdit)) })
      panel.querySelectorAll('[data-grad-del]').forEach((b) => {
        b.onclick = () => openModal({
          title: '删除梯度规则',
          bodyHTML: `<div class="field"><label>原因</label><input id="gdd-rsn" class="input" required></div>`,
          footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="gdd-go" class="btn danger">删除</button>`,
          onMount: () => {
            document.getElementById('gdd-go').onclick = async () => {
              const r = await mutate(`/api/admin/gradient-rules/${b.dataset.gradDel}`, { reason: document.getElementById('gdd-rsn').value }, '已删除规则', 'DELETE')
              if (r) closeModal()
            }
          },
        })
      })

      document.getElementById('pr-sync').onclick = () => openModal({
        title: '同步 CPAMP 模型价格',
        bodyHTML: `
          <div class="field"><label>版本名（留空自动生成）</label><input id="ps-name" class="input"></div>
          <div class="field"><label>原因</label><input id="ps-rsn" class="input" required></div>
          <div id="ps-status" class="notice" style="display:none;margin-top:8px"></div>`,
        footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="ps-go" class="btn primary">同步并重算</button>`,
        onMount: () => {
          const btn = document.getElementById('ps-go')
          const statusEl = document.getElementById('ps-status')
          btn.onclick = async () => {
            const reasonEl = document.getElementById('ps-rsn')
            const reason = reasonEl.value.trim()
            if (!reason) {
              statusEl.className = 'notice err'
              statusEl.textContent = '请填写同步原因'
              statusEl.style.display = 'block'
              reasonEl.focus()
              return
            }
            statusEl.className = 'notice'
            statusEl.textContent = '正在向 CPAMP 同步模型价格并重算开放账期，请稍候...'
            statusEl.style.display = 'block'
            try {
              btn.disabled = true
              btn.textContent = '同步中...'
              const res = await api('/api/admin/pricing-versions/sync', {
                body: { name: document.getElementById('ps-name').value.trim() || null, reason },
                method: 'POST',
              })
              notify('价格已同步并重算开放账期')
              closeModal()
              await load()
              return res
            } catch (exc) {
              statusEl.className = 'notice err'
              statusEl.textContent = exc.message
              statusEl.style.display = 'block'
              notify(exc.message, 'err')
            } finally {
              if (btn.isConnected) {
                btn.disabled = false
                btn.textContent = '同步并重算'
              }
            }
          }
        },
      })

      const openPriceDlg = (m = null) => openModal({
        title: m ? `编辑价格 · ${m.model}` : '新增/覆盖模型价格',
        bodyHTML: `
          <div class="field"><label>模型名</label><input id="pm-mod" class="input mono" value="${esc(m?.model || '')}" ${m ? 'disabled' : ''}></div>
          <div class="grid-2" style="margin-bottom:0">
            <div class="field"><label>Input ($/1M)</label><input id="pm-in" class="input" value="${esc(m?.default?.input?.usd_per_million || '')}"></div>
            <div class="field"><label>Output ($/1M)</label><input id="pm-out" class="input" value="${esc(m?.default?.output?.usd_per_million || '')}"></div>
            <div class="field"><label>Cache Read ($/1M)</label><input id="pm-cr" class="input" value="${esc(m?.default?.cache_read?.usd_per_million || '0')}"></div>
            <div class="field"><label>Cache Creation ($/1M)</label><input id="pm-cc" class="input" value="${esc(m?.default?.cache_creation?.usd_per_million || '0')}"></div>
          </div>
          <div class="field"><label>修改原因</label><input id="pm-rsn" class="input" required></div>`,
        footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="pm-go" class="btn primary">保存并重算</button>`,
        onMount: () => {
          document.getElementById('pm-go').onclick = async () => {
            const r = await mutate('/api/admin/pricing-rules', {
              model: document.getElementById('pm-mod').value,
              input_usd_per_million: document.getElementById('pm-in').value,
              output_usd_per_million: document.getElementById('pm-out').value,
              cache_read_usd_per_million: document.getElementById('pm-cr').value,
              cache_creation_usd_per_million: document.getElementById('pm-cc').value,
              context_tiers: m?.context_tiers?.map((c) => ({
                threshold_tokens: c.threshold_tokens, service_tier: c.service_tier,
                input_usd_per_million: c.input.usd_per_million, output_usd_per_million: c.output.usd_per_million,
                cache_read_usd_per_million: c.cache_read.usd_per_million, cache_creation_usd_per_million: c.cache_creation.usd_per_million,
              })) || [],
              reason: document.getElementById('pm-rsn').value,
            }, '价格已更新并重算开放账期', 'PUT')
            if (r) closeModal()
          }
        },
      })
      document.getElementById('pr-add').onclick = () => openPriceDlg(null)
      panel.querySelectorAll('[data-pr-edit]').forEach((b) => { b.onclick = () => openPriceDlg((adm.pricing_rules?.models || []).find((m) => m.model === b.dataset.prEdit)) })

      const openMultDlg = (m = null) => openModal({
        title: m ? `设置模型倍率 · ${m.model}` : '设置模型倍率',
        bodyHTML: `
          <div class="field"><label>模型名</label><input id="mm-mod" class="input mono" value="${esc(m?.model || '')}" ${m ? 'disabled' : ''} placeholder="例如 gpt-6.3-astra"></div>
          <div class="field"><label>倍率（例如 3 或 0.5；留空或填 1 恢复默认 1x）</label><input id="mm-mult" class="input" value="${esc(m?.multiplier || '1')}" placeholder="1"></div>
          <div class="field"><label>修改原因</label><input id="mm-rsn" class="input" required></div>`,
        footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="mm-go" class="btn primary">保存并重算</button>`,
        onMount: () => {
          document.getElementById('mm-go').onclick = async (e) => {
            const r = await mutate('/api/admin/model-multipliers', {
              model: document.getElementById('mm-mod').value,
              multiplier: document.getElementById('mm-mult').value,
              reason: document.getElementById('mm-rsn').value,
            }, '模型倍率已更新并重算开放账期', 'PUT', e.currentTarget, '保存中...')
            if (r) closeModal()
          }
        },
      })
      document.getElementById('pr-mult').onclick = () => openMultDlg(null)
      panel.querySelectorAll('[data-pr-mult]').forEach((b) => { b.onclick = () => openMultDlg((adm.pricing_rules?.models || []).find((m) => m.model === b.dataset.prMult)) })
    }

    if (tab === 'adjustments') {
      panel.innerHTML = `
        <div class="actions" style="margin-bottom:14px">
          <button id="adj-cash" type="button" class="btn primary">新增金额调账 (分)</button>
          <button id="adj-man" type="button" class="btn primary">新增人工等效用量 (USD)</button>
          <button id="adj-tr" type="button" class="btn">Key 归属转移</button>
        </div>
        <section class="sheet">
          <div class="sheet-head"><h2 class="sheet-title">人工等效用量补录 (${(adm.manual_usage_adjustments || []).length})</h2></div>
          <div class="sheet-body flush">
            <table>
              <thead><tr><th>账期</th><th>用户</th><th>分组</th><th class="num">等效用量 USD</th><th>原因</th><th class="num">操作</th></tr></thead>
              <tbody>${(adm.manual_usage_adjustments || []).map((m) => `
                <tr>
                  <td class="mono">${esc(m.cycle)}</td><td>${esc(m.user)}</td><td>${esc(m.group || '-')}</td>
                  <td class="num">${money(m.amount_usd)}</td><td>${esc(m.reason)}</td>
                  <td class="num">${m.editable ? `<button type="button" class="btn sm" data-medit="${m.id}">编辑</button>` : ''}</td>
                </tr>`).join('')}
              </tbody>
            </table>
          </div>
        </section>`

      document.getElementById('adj-cash').onclick = () => openModal({
        title: '新增账单金额调账',
        bodyHTML: `
          <div class="field"><label>开放账期</label><select id="ac-cy" class="select">${openCycles.map((c) => `<option value="${esc(c.name)}">${esc(c.name)}</option>`).join('')}</select></div>
          <div class="field"><label>用户</label><select id="ac-uid" class="select">${regUsers.map((u) => `<option value="${u.id}">${esc(u.name)}</option>`).join('')}</select></div>
          <div class="field"><label>金额（分，正数加收，负数减免）</label><input id="ac-amt" class="input" type="number"></div>
          <div class="field"><label>原因</label><input id="ac-rsn" class="input" required></div>`,
        footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="ac-go" class="btn primary">提交</button>`,
        onMount: () => {
          document.getElementById('ac-go').onclick = async () => {
            const r = await mutate('/api/admin/adjustments', {
              cycle: document.getElementById('ac-cy').value, telegram_user_id: Number(document.getElementById('ac-uid').value),
              amount_cents: Number(document.getElementById('ac-amt').value), reason: document.getElementById('ac-rsn').value,
            }, '调账已记录')
            if (r) closeModal()
          }
        },
      })

      const openManDlg = (m = null) => openModal({
        title: m ? `编辑人工补录 #${m.id}` : '新增人工等效用量补录',
        bodyHTML: `
          <div class="field"><label>开放账期</label><select id="mn-cy" class="select">${openCycles.map((c) => `<option value="${esc(c.name)}" ${m?.cycle === c.name ? 'selected' : ''}>${esc(c.name)}</option>`).join('')}</select></div>
          <div class="field"><label>资源池</label><select id="mn-pl" class="select">${activePools.map((p) => `<option value="${p.id}" ${m?.pool_id === p.id ? 'selected' : ''}>${esc(p.name)}</option>`).join('')}</select></div>
          <div class="field"><label>上游分组</label><select id="mn-grp" class="select">${(adm.upstream_groups || []).map((g) => `<option value="${g.id}" ${m?.group_id === g.id ? 'selected' : ''}>${esc(g.name)}</option>`).join('')}</select></div>
          <div class="field"><label>用户</label><select id="mn-uid" class="select">${regUsers.map((u) => `<option value="${u.id}" ${m?.user_id === u.id ? 'selected' : ''}>${esc(u.name)}</option>`).join('')}</select></div>
          <div class="field"><label>等效用量 USD</label><input id="mn-amt" class="input" value="${esc(m?.amount_usd || '')}" placeholder="100.5"></div>
          <div class="field"><label>原因</label><input id="mn-rsn" class="input" value="${esc(m?.reason || '')}" required></div>`,
        footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="mn-go" class="btn primary">保存</button>`,
        onMount: () => {
          document.getElementById('mn-go').onclick = async () => {
            const path = m ? `/api/admin/manual-usage-adjustments/${m.id}` : '/api/admin/manual-usage-adjustments'
            const r = await mutate(path, {
              cycle: document.getElementById('mn-cy').value, pool_id: Number(document.getElementById('mn-pl').value),
              group_id: Number(document.getElementById('mn-grp').value), telegram_user_id: Number(document.getElementById('mn-uid').value),
              amount_usd: document.getElementById('mn-amt').value, reason: document.getElementById('mn-rsn').value,
            }, '人工用量已保存', m ? 'PUT' : 'POST')
            if (r) closeModal()
          }
        },
      })
      document.getElementById('adj-man').onclick = () => openManDlg(null)
      panel.querySelectorAll('[data-medit]').forEach((b) => { b.onclick = () => openManDlg((adm.manual_usage_adjustments || []).find((m) => String(m.id) === b.dataset.medit)) })

      document.getElementById('adj-tr').onclick = () => openModal({
        title: 'API Key 归属转移',
        bodyHTML: `
          <div class="field"><label>Key</label><select id="tr-k" class="select">${(adm.keys || []).map((k) => `<option value="${k.id}">${esc(k.masked)} (${esc(k.owner)})</option>`).join('')}</select></div>
          <div class="field"><label>新归属用户</label><select id="tr-u" class="select">${regUsers.map((u) => `<option value="${u.id}">${esc(u.name)}</option>`).join('')}</select></div>
          <div class="field"><label>原因</label><input id="tr-rsn" class="input" required></div>
          <label style="display:flex;gap:8px;align-items:center"><input id="tr-ok" type="checkbox"> 确认变更归属（仅影响转移后的新事件）</label>`,
        footerHTML: `<button type="button" class="btn" data-close>取消</button><button type="button" id="tr-go" class="btn primary">确认转移</button>`,
        onMount: () => {
          document.getElementById('tr-go').onclick = async () => {
            const r = await mutate('/api/admin/ownership-transfers', {
              key_id: Number(document.getElementById('tr-k').value),
              telegram_user_id: Number(document.getElementById('tr-u').value),
              reason: document.getElementById('tr-rsn').value,
              confirm_transfer: document.getElementById('tr-ok').checked,
            }, 'Key 归属已转移')
            if (r) closeModal()
          }
        },
      })
    }
  }

  const load = async () => {
    root.innerHTML = `<div class="muted">加载管理快照...</div>`
    try {
      snap = await api('/api/admin/snapshot')
      draw()
    } catch (exc) {
      root.innerHTML = `<div class="notice err">${esc(exc.message)}</div>`
    }
  }
  load()
}
