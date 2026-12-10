<script setup>
import { ref, onMounted } from 'vue'

const props = defineProps({ apiBase: String })
const rows = ref([])
const error = ref('')
const open = ref({})     // txn -> bool
const details = ref({})  // txn -> segments

async function load() {
  try {
    const res = await fetch(`${props.apiBase}/api/admin/orders`)
    if (!res.ok) throw new Error(`HTTP ${res.status}`)
    const json = await res.json()
    rows.value = json.data || []
    error.value = ''
  } catch (e) {
    error.value = `加载失败：${e.message}`
  }
}

async function toggle(o) {
  const txn = o.transactionId
  if (open.value[txn]) {
    open.value[txn] = false
    return
  }
  try {
    const res = await fetch(`${props.apiBase}/api/admin/orders/${encodeURIComponent(txn)}`)
    if (!res.ok) throw new Error(`HTTP ${res.status}`)
    const json = await res.json()
    details.value[txn] = json.segments || []
    open.value[txn] = true
  } catch (e) {
    error.value = `加载明细失败：${e.message}`
  }
}

const periodName = { sharp: '尖', peak: '峰', flat: '平', valley: '谷' }

onMounted(load)
</script>

<template>
  <section>
    <div class="page-header">
      <div>
        <h2 class="page-title">充电订单</h2>
        <p class="page-desc">全量交易流水，点击行首展开查看分时计费明细与电价版本快照</p>
      </div>
      <div class="page-actions">
        <button class="btn btn-sm" @click="load">刷新数据</button>
      </div>
    </div>

    <div class="stat-grid">
      <div class="stat-card">
        <div class="stat-icon blue"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M9 5H7a2 2 0 00-2 2v12a2 2 0 002 2h10a2 2 0 002-2V7a2 2 0 00-2-2h-2M9 5a2 2 0 002 2h2a2 2 0 002-2M9 5a2 2 0 012-2h2a2 2 0 012 2m-6 9l2 2 4-4" /></svg></div>
        <div><div class="stat-value">{{ rows.length }}</div><div class="stat-label">订单总数</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon green"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M9 12l2 2 4-4m6 2a9 9 0 11-18 0 9 9 0 0118 0z" /></svg></div>
        <div><div class="stat-value">{{ rows.filter(o => o.state === 'completed').length }}</div><div class="stat-label">已完成</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon red"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 8v4m0 4h.01M10.29 3.86L1.82 18a2 2 0 001.71 3h16.94a2 2 0 001.71-3L13.71 3.86a2 2 0 00-3.42 0z" /></svg></div>
        <div><div class="stat-value">{{ rows.filter(o => o.state === 'exception').length }}</div><div class="stat-label">异常单</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon orange"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M13 10V3L4 14h7v7l9-11h-7z" /></svg></div>
        <div><div class="stat-value">{{ rows.filter(o => o.offline).length }}</div><div class="stat-label">离线补单</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon purple"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 8v4l3 3m6-3a9 9 0 11-18 0 9 9 0 0118 0z" /></svg></div>
        <div><div class="stat-value">{{ rows.filter(o => o.state === 'charging').length }}</div><div class="stat-label">充电中</div></div>
      </div>
    </div>

    <p v-if="error" class="error">{{ error }}</p>

    <div class="card">
      <div class="card-head">
        <span class="card-title">订单列表</span>
        <span class="card-subtitle">共 {{ rows.length }} 条记录</span>
      </div>
      <div class="table-wrap">
        <table class="data-table">
          <thead>
            <tr>
              <th style="width: 44px;"></th><th>交易流水号</th><th>设备 / 枪</th><th>状态</th>
              <th class="text-right">桩端金额</th><th class="text-right">平台金额</th><th class="text-right">实收</th><th>电价版本</th>
            </tr>
          </thead>
          <tbody>
            <template v-for="o in rows" :key="o.transactionId">
              <tr>
                <td><button class="btn btn-sm expand" @click="toggle(o)">{{ open[o.transactionId] ? '−' : '+' }}</button></td>
                <td class="mono">{{ o.transactionId.slice(0, 12) }}…</td>
                <td>{{ o.deviceId }} / {{ o.gunNo }}</td>
                <td>
                  <span class="status-tag" :class="o.state === 'completed' ? 'tag-success' : o.state === 'exception' ? 'tag-danger' : 'tag-info'">
                    {{ o.state }}
                  </span>
                </td>
                <td class="amount text-right">{{ o.pileAmount }}</td>
                <td class="amount text-right">{{ o.platformAmount }}</td>
                <td class="amount text-right">{{ o.chargeAmount }}</td>
                <td class="mono small">{{ o.tariffVersionId }}</td>
              </tr>
              <tr v-if="open[o.transactionId]" class="detail-row">
                <td colspan="8">
                  <div class="detail">
                    <div class="meta">
                      电量 {{ (o.energyUnits / 10000).toFixed(4) }} kWh ·
                      用户 {{ o.userId || '—' }} ·
                      <span class="status-tag" :class="o.offline ? 'tag-warning' : 'tag-muted'">{{ o.offline ? '离线补单' : '在线' }}</span>
                      <span v-if="o.exceptionReason"> · 备注 {{ o.exceptionReason }}</span>
                    </div>
                    <table class="inner">
                      <thead><tr><th>时段</th><th class="text-right">单价 (元/kWh)</th><th class="text-right">电量 (kWh)</th><th class="text-right">金额</th></tr></thead>
                      <tbody>
                        <tr v-for="(s, i) in (details[o.transactionId] || [])" :key="i">
                          <td><span class="status-tag tag-info">{{ periodName[s.period] || s.period }}</span></td>
                          <td class="amount text-right">{{ s.price }}</td>
                          <td class="amount text-right">{{ (s.energyUnits / 10000).toFixed(4) }}</td>
                          <td class="amount text-right">{{ s.amount }}</td>
                        </tr>
                        <tr v-if="!(details[o.transactionId] || []).length"><td colspan="4" class="empty-cell">无分时明细</td></tr>
                      </tbody>
                    </table>
                  </div>
                </td>
              </tr>
            </template>
            <tr v-if="!rows.length"><td colspan="8" class="empty-cell">暂无订单</td></tr>
          </tbody>
        </table>
      </div>
    </div>
  </section>
</template>

<style scoped>
.expand { width: 28px; height: 28px; padding: 0; font-size: 15px; line-height: 1; }
.detail-row td { background: #f8fafc; }
.detail { padding: 4px 0 8px; }
.meta { font-size: 12px; color: var(--color-text-secondary); margin-bottom: 10px; }
.inner { width: auto; min-width: 480px; border-collapse: collapse; font-size: 12px; background: #fff; }
.inner th { background: var(--color-table-head); color: var(--color-text-secondary); font-weight: 600; padding: 8px 12px; border-bottom: 1px solid var(--color-divider); }
.inner td { padding: 8px 12px; border-bottom: 1px solid var(--color-divider); }
</style>
