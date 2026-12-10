<script setup>
import { ref, onMounted } from 'vue'

const props = defineProps({ apiBase: String })
const rows = ref([])
const error = ref('')
const notice = ref('')
const operator = ref('admin')
const busy = ref('')
const decisions = ref({})
const customs = ref({})

async function load() {
  try {
    const res = await fetch(`${props.apiBase}/api/admin/exceptions`)
    if (!res.ok) throw new Error(`HTTP ${res.status}`)
    const json = await res.json()
    rows.value = json.data || []
    for (const e of rows.value) {
      if (!decisions.value[e.transactionId]) decisions.value[e.transactionId] = 'platform'
    }
    error.value = ''
  } catch (e) {
    error.value = `加载失败：${e.message}`
  }
}

async function resolve(e) {
  const txn = e.transactionId
  const decision = decisions.value[txn]
  const body = { transactionId: txn, decision, operator: operator.value, note: '' }
  if (decision === 'custom') body.amount = customs.value[txn] || ''
  busy.value = txn
  notice.value = ''
  try {
    const res = await fetch(`${props.apiBase}/api/admin/exceptions/resolve`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    })
    const json = await res.json()
    if (!res.ok) throw new Error(json.error || `HTTP ${res.status}`)
    notice.value = `已处置 ${txn.slice(0, 12)}…：扣款 ${json.chargedAmount}，余额 ${json.walletBalance}`
    error.value = ''
    await load()
  } catch (err) {
    error.value = `处置失败：${err.message}`
  } finally {
    busy.value = ''
  }
}

onMounted(load)
</script>

<template>
  <section>
    <div class="page-header">
      <div>
        <h2 class="page-title">异常单处置</h2>
        <p class="page-desc">桩端与平台金额不一致的交易，处置会真实扣款并写审计，重复处置不会重复扣款</p>
      </div>
      <div class="page-actions">
        <button class="btn btn-sm" @click="load">刷新数据</button>
      </div>
    </div>

    <div class="stat-grid">
      <div class="stat-card">
        <div class="stat-icon orange"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 8v4m0 4h.01M10.29 3.86L1.82 18a2 2 0 001.71 3h16.94a2 2 0 001.71-3L13.71 3.86a2 2 0 00-3.42 0z" /></svg></div>
        <div><div class="stat-value">{{ rows.length }}</div><div class="stat-label">异常单总数</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon red"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 9v2m0 4h.01m-6.93 5h13.86a2 2 0 001.74-3l-6.93-12a2 2 0 00-3.48 0L2.26 16a2 2 0 001.74 3z" /></svg></div>
        <div><div class="stat-value">{{ rows.filter(e => !e.resolved).length }}</div><div class="stat-label">待处置</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon green"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M9 12l2 2 4-4m6 2a9 9 0 11-18 0 9 9 0 0118 0z" /></svg></div>
        <div><div class="stat-value">{{ rows.filter(e => e.resolved).length }}</div><div class="stat-label">已处置</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon purple"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M16 7a4 4 0 11-8 0 4 4 0 018 0zM12 14a7 7 0 00-7 7h14a7 7 0 00-7-7z" /></svg></div>
        <div><div class="stat-value" style="font-size: 15px;">{{ operator }}</div><div class="stat-label">当前处理人</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon blue"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M9 12h6m-6 4h6m2 5H7a2 2 0 01-2-2V5a2 2 0 012-2h5.586a1 1 0 01.707.293l5.414 5.414a1 1 0 01.293.707V19a2 2 0 01-2 2z" /></svg></div>
        <div><div class="stat-value">审计</div><div class="stat-label">每笔处置留痕</div></div>
      </div>
    </div>

    <p v-if="error" class="error">{{ error }}</p>
    <p v-if="notice" class="notice">{{ notice }}</p>

    <div class="filter-bar">
      <div class="filter-item">
        <label class="filter-label">处理人</label>
        <input v-model="operator" class="input input-narrow" />
      </div>
      <div class="filter-spacer"></div>
      <span class="filter-meta">处置方式：平台重算 / 桩端上报 / 人工自定义</span>
    </div>

    <div class="card">
      <div class="card-head">
        <span class="card-title">异常单列表</span>
        <span class="card-subtitle">共 {{ rows.length }} 条记录</span>
      </div>
      <div class="table-wrap">
        <table class="data-table">
          <thead>
            <tr>
              <th>流水号</th><th>原因码</th><th class="text-right">桩端金额</th><th class="text-right">平台金额</th><th class="text-right">差额</th>
              <th>处置方式</th><th style="width: 110px;">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="e in rows" :key="e.id">
              <td class="mono">{{ (e.transactionId || '').slice(0, 12) }}…</td>
              <td><span class="status-tag tag-danger">{{ e.reasonCode }}</span></td>
              <td class="amount text-right">{{ e.pileAmount }}</td>
              <td class="amount text-right">{{ e.platformAmount }}</td>
              <td class="amount text-right">{{ e.diff }}</td>
              <td>
                <template v-if="!e.resolved">
                  <select v-model="decisions[e.transactionId]" class="select" style="width: 150px;">
                    <option value="platform">平台 {{ e.platformAmount }}</option>
                    <option value="pile">桩端 {{ e.pileAmount }}</option>
                    <option value="custom">自定义</option>
                  </select>
                  <input v-if="decisions[e.transactionId] === 'custom'"
                         v-model="customs[e.transactionId]" class="input input-narrow input-mono" style="margin-left: 8px;" placeholder="0.75" />
                </template>
                <span v-else class="status-tag tag-success">已处置</span>
              </td>
              <td>
                <button v-if="!e.resolved" class="btn btn-sm btn-primary" :disabled="busy === e.transactionId" @click="resolve(e)">
                  {{ busy === e.transactionId ? '处理中…' : '确认处置' }}
                </button>
              </td>
            </tr>
            <tr v-if="!rows.length"><td colspan="7" class="empty-cell">无异常单</td></tr>
          </tbody>
        </table>
      </div>
    </div>
  </section>
</template>
