<script setup>
import { ref, computed, onMounted, watch } from 'vue'
import PricePlanDialog from './PricePlanDialog.vue'

const props = defineProps({ apiBase: String })
const tenantId = ref('T1')
const stationId = ref('S1')
const view = ref('current') // current | history
const deviceTypes = ref([])
const selectedType = ref('')
const current = ref([])
const history = ref([])
const error = ref('')
const notice = ref('')
const showDialog = ref(false)
const detailPlan = ref(null)
const delivering = ref(false)

function req(path, opts) {
  return fetch(`${props.apiBase}${path}`, opts).then(async (res) => {
    const json = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(json.error || `HTTP ${res.status}`)
    return json
  })
}

async function load() {
  try {
    const q = `tenantId=${encodeURIComponent(tenantId.value)}&stationId=${encodeURIComponent(stationId.value)}`
    const [t, c, h] = await Promise.all([
      req(`/api/admin/device-types?tenantId=${encodeURIComponent(tenantId.value)}`),
      req(`/api/admin/price-plans?${q}&view=current`),
      req(`/api/admin/price-plans?${q}&view=history`),
    ])
    deviceTypes.value = t.data || []
    current.value = c.data || []
    history.value = h.data || []
    if (!selectedType.value && deviceTypes.value.length) {
      selectedType.value = deviceTypes.value[0].name
    }
    error.value = ''
  } catch (e) {
    error.value = `加载失败：${e.message}`
  }
}

const activePlans = computed(() => {
  if (!selectedType.value) return current.value
  return current.value.filter((p) => p.deviceType === selectedType.value)
})

const delivered = computed(() => activePlans.value.reduce((n, p) => n + (p.deliveredCount || 0), 0))
const succeeded = computed(() => activePlans.value.reduce((n, p) => n + (p.successCount || 0), 0))
const activePlan = computed(() => activePlans.value[0] || null)

const fmtPrice = (v) => {
  const s = String(v || '0')
  const [i, f = ''] = s.split('.')
  return `${i}.${f.padEnd(4, '0').slice(0, 4)}`
}
const totalOf = (seg) => {
  const sum = (Number(seg.elecPrice) || 0) + (Number(seg.servicePrice) || 0)
  return sum.toFixed(4)
}
const periodLabel = (p) => ({ sharp: '尖', peak: '峰', flat: '平', valley: '谷' }[p] || p)
const periodClass = (p) => ({ sharp: 'tag-danger', peak: 'tag-warning', flat: 'tag-info', valley: 'tag-success' }[p] || 'tag-info')
const timeOf = (plan) => plan?.createdAt ? new Date(plan.createdAt).toLocaleString('zh-CN', { hour12: false }) : '—'

function viewDelivery(p) {
  detailPlan.value = p
}

async function deliver() {
  const plan = activePlan.value
  if (!plan) {
    error.value = '当前设备类型没有可下发的定价'
    return
  }
  delivering.value = true
  notice.value = ''
  try {
    const res = await fetch(`${props.apiBase}/api/admin/price-plans/${encodeURIComponent(plan.id)}/deliver`, {
      method: 'POST',
    })
    const json = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(json.error || `HTTP ${res.status}`)
    notice.value = `已下发 ${json.sent} 台桩；目标 ${(json.targeted || []).join('、') || '无'}${
      (json.skipped || []).length ? `；跳过（离线/充电中）${json.skipped.join('、')}` : ''}`
    error.value = ''
    await load()
  } catch (e) {
    error.value = `下发失败：${e.message}`
  } finally {
    delivering.value = false
  }
}

onMounted(load)
watch([tenantId, stationId], load)
</script>

<template>
  <section>
    <div class="page-header">
      <div>
        <h2 class="page-title">设置定价</h2>
        <p class="page-desc">按设备类型配置分时电价，支持即时/定时生效与一键下发到桩</p>
      </div>
      <div class="page-actions">
        <button class="btn btn-primary btn-sm" @click="showDialog = true">调整定价</button>
        <button class="btn btn-sm" :disabled="delivering || !activePlan" @click="deliver">
          {{ delivering ? '下发中…' : '下发到桩' }}
        </button>
      </div>
    </div>

    <p v-if="error" class="error">{{ error }}</p>
    <p v-if="notice" class="notice">{{ notice }}</p>

    <div class="filter-bar">
      <div class="filter-item">
        <label class="filter-label">租户 ID</label>
        <input v-model="tenantId" class="input input-narrow" @change="load" />
      </div>
      <div class="filter-item">
        <label class="filter-label">场站 ID</label>
        <input v-model="stationId" class="input input-narrow" @change="load" />
      </div>
      <div class="filter-spacer"></div>
      <span class="filter-meta">{{ history.length }} 条历史定价</span>
    </div>

    <div class="tabs">
      <button class="tab" :class="{ active: view === 'current' }" @click="view = 'current'">当前价格</button>
      <button class="tab" :class="{ active: view === 'history' }" @click="view = 'history'">历史定价</button>
    </div>

    <template v-if="view === 'current'">
      <div class="stat-grid">
        <div class="stat-card">
          <div class="stat-icon blue"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M5 20h14M6 20V8l6-4 6 4v12M9 12h6M9 16h6" /></svg></div>
          <div><div class="stat-value">{{ delivered }}</div><div class="stat-label">已下发桩数</div></div>
        </div>
        <div class="stat-card">
          <div class="stat-icon green"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M9 12l2 2 4-4m6 2a9 9 0 11-18 0 9 9 0 0118 0z" /></svg></div>
          <div><div class="stat-value">{{ succeeded }}</div><div class="stat-label">下发成功</div></div>
        </div>
        <div class="stat-card">
          <div class="stat-icon purple"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 2v20M17 5H9.5a3.5 3.5 0 000 7h5a3.5 3.5 0 010 7H6" /></svg></div>
          <div><div class="stat-value">{{ activePlan?.segments?.length || 0 }}</div><div class="stat-label">时段分段</div></div>
        </div>
        <div class="stat-card">
          <div class="stat-icon orange"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M19 11H5m14 0a2 2 0 012 2v6a2 2 0 01-2 2H5a2 2 0 01-2-2v-6a2 2 0 012-2m14 0V9a2 2 0 00-2-2M5 11V9a2 2 0 012-2m0 0V5a2 2 0 012-2h6a2 2 0 012 2v2M7 7h10" /></svg></div>
          <div><div class="stat-value" style="font-size: 15px;">{{ selectedType || '—' }}</div><div class="stat-label">当前设备类型</div></div>
        </div>
        <div class="stat-card">
          <div class="stat-icon red"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 8v4l3 3m6-3a9 9 0 11-18 0 9 9 0 0118 0z" /></svg></div>
          <div><div class="stat-value">{{ timeOf(activePlan).slice(0, 10) }}</div><div class="stat-label">生效日期</div></div>
        </div>
      </div>

      <div class="card">
        <div class="card-head">
          <span class="card-title">设备类型</span>
          <span class="card-subtitle">选择类型查看对应价格方案</span>
        </div>
        <div class="cards">
          <button v-for="t in deviceTypes" :key="t.name" class="type-card"
                  :class="{ active: selectedType === t.name }" @click="selectedType = t.name">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M13 2L4.09 13.11a1 1 0 00.77 1.63H11l-1 7.26 8.91-11.11a1 1 0 00-.77-1.63H12l1-7.26z" /></svg>
            <span class="card-name">{{ t.name }}</span>
            <span class="card-count">{{ t.count }} 台</span>
          </button>
        </div>
      </div>

      <div class="card">
        <div class="card-head">
          <span class="card-title">当前价格方案</span>
          <span class="card-subtitle">{{ activePlan?.segments?.length || 0 }} 个时段</span>
        </div>
        <div class="table-wrap">
          <table class="data-table">
            <thead>
              <tr><th style="width: 60px;">序号</th><th>时间段</th><th>时段</th><th class="text-right">电费单价 (元/kWh)</th><th class="text-right">服务费单价 (元/kWh)</th><th class="text-right">总单价 (元/kWh)</th></tr>
            </thead>
            <tbody>
              <tr v-for="seg in activePlan?.segments || []" :key="seg.seq">
                <td>{{ seg.seq }}</td>
                <td class="mono">{{ String(Math.floor(seg.startMin/60)).padStart(2,'0') }}:{{ String(seg.startMin%60).padStart(2,'0') }}~{{ String(Math.floor(seg.endMin/60)).padStart(2,'0') }}:{{ String(seg.endMin%60).padStart(2,'0') }}</td>
                <td><span class="status-tag" :class="periodClass(seg.period)">{{ periodLabel(seg.period) }}</span></td>
                <td class="amount text-right">{{ fmtPrice(seg.elecPrice) }}</td>
                <td class="amount text-right">{{ fmtPrice(seg.servicePrice) }}</td>
                <td class="amount text-right" style="font-weight: 600; color: var(--color-text-primary);">{{ totalOf(seg) }}</td>
              </tr>
              <tr v-if="!activePlan"><td colspan="6" class="empty-cell">暂无当前价格，点击「调整定价」创建</td></tr>
            </tbody>
          </table>
        </div>
      </div>
    </template>

    <template v-else>
      <div class="card">
        <div class="card-head">
          <span class="card-title">历史定价</span>
          <span class="card-subtitle">共 {{ history.length }} 条记录</span>
        </div>
        <div class="table-wrap">
          <table class="data-table">
            <thead>
              <tr><th>生效时间</th><th>场站</th><th>设备类型</th><th>状态</th><th>电价来源</th><th>电价说明</th><th>操作人</th><th style="width: 150px;">操作</th></tr>
            </thead>
            <tbody>
              <tr v-for="p in history" :key="p.id">
                <td class="mono small">{{ timeOf(p) }}</td>
                <td class="mono">{{ p.stationId }}</td>
                <td>{{ p.deviceType }}</td>
                <td><span class="status-tag" :class="p.status === 'valid' ? 'tag-success' : 'tag-muted'">{{ p.status === 'valid' ? '有效' : '无效' }}</span></td>
                <td>{{ p.source === 'manual' ? '人工定价' : p.source }}</td>
                <td class="dim">{{ p.note || p.source === 'manual' ? (p.note || '人工定价') : '—' }}</td>
                <td>{{ p.operator }}</td>
                <td>
                  <button class="btn btn-sm btn-text" @click="detailPlan = p">详情</button>
                  <button class="btn btn-sm btn-text" @click="viewDelivery(p)">柜下发记录</button>
                </td>
              </tr>
              <tr v-if="!history.length"><td colspan="8" class="empty-cell">暂无历史定价</td></tr>
            </tbody>
          </table>
        </div>
      </div>
    </template>

    <!-- 定价详情弹窗 -->
    <div v-if="detailPlan" class="modal-mask" @click.self="detailPlan = null">
      <div class="modal" style="width: 860px;">
        <div class="modal-head">
          <span>定价详情 · 模型 {{ detailPlan.modelCode }}</span>
          <button class="modal-close" @click="detailPlan = null">×</button>
        </div>
        <div class="modal-body">
          <p class="detail-meta">设备类型 {{ detailPlan.deviceType }} · 状态 {{ detailPlan.status === 'valid' ? '有效' : '无效' }} ·
             下发 {{ detailPlan.deliveredCount || 0 }} 台 / 成功 {{ detailPlan.successCount || 0 }} 台 ·
             操作人 {{ detailPlan.operator }}</p>
          <table class="data-table" style="min-width: 0;">
            <thead><tr><th>序号</th><th>时间</th><th>时段</th><th class="text-right">电费</th><th class="text-right">服务费</th><th class="text-right">总单价</th></tr></thead>
            <tbody>
              <tr v-for="seg in detailPlan.segments" :key="seg.seq">
                <td>{{ seg.seq }}</td>
                <td class="mono">{{ String(Math.floor(seg.startMin/60)).padStart(2,'0') }}:{{ String(seg.startMin%60).padStart(2,'0') }}~{{ String(Math.floor(seg.endMin/60)).padStart(2,'0') }}:{{ String(seg.endMin%60).padStart(2,'0') }}</td>
                <td><span class="status-tag" :class="periodClass(seg.period)">{{ periodLabel(seg.period) }}</span></td>
                <td class="amount text-right">{{ fmtPrice(seg.elecPrice) }}</td>
                <td class="amount text-right">{{ fmtPrice(seg.servicePrice) }}</td>
                <td class="amount text-right">{{ totalOf(seg) }}</td>
              </tr>
            </tbody>
          </table>
        </div>
        <div class="modal-footer">
          <button class="btn" @click="detailPlan = null">关闭</button>
        </div>
      </div>
    </div>

    <PricePlanDialog v-if="showDialog" :api-base="apiBase" :tenant-id="tenantId"
                     :station-id="stationId" :device-types="deviceTypes"
                     :initial-plan="activePlan" @close="showDialog = false"
                     @saved="(msg) => { notice = msg; showDialog = false; load() }" />
  </section>
</template>

<style scoped>
.card + .card { margin-top: 16px; }
.cards { display: flex; gap: 12px; flex-wrap: wrap; }
.type-card {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 4px;
  min-width: 168px;
  padding: 14px 16px;
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
  background: #fff;
  cursor: pointer;
  text-align: left;
  transition: all 0.2s ease;
}
.type-card svg { width: 20px; height: 20px; color: var(--color-primary); margin-bottom: 2px; }
.type-card .card-name { font-size: 13px; font-weight: 600; color: var(--color-text-primary); }
.type-card .card-count { font-size: 12px; color: var(--color-text-placeholder); }
.type-card:hover { border-color: var(--color-primary); box-shadow: var(--shadow-sm); }
.type-card.active { border-color: var(--color-primary); background: var(--color-primary-lighter); box-shadow: 0 0 0 2px var(--color-primary-light); }
.detail-meta { font-size: 13px; color: var(--color-text-secondary); margin-bottom: 16px; }
</style>
