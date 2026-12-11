<script setup>
import { ref, computed, onMounted, onUnmounted } from 'vue'

const props = defineProps({ apiBase: String })
const emit = defineEmits(['view-order'])

const tenantId = ref('T1')
const stationFilter = ref('')
const stations = ref([])
const devices = ref([])
const connectors = ref([])
const orders = ref([])
const error = ref('')
const streamStatus = ref('connecting')
const expanded = ref({ charging: true, idle: true, occupied: true, offline: true })

// 功率估算：SSE 每次 MeterValues 带累计 energyWh，做时间差分。
const powerMap = ref({})      // key -> { kw, ts }
const lastMeter = ref({})     // key -> { energyWh, ts }
const sparkline = ref([])     // 最近 40 个总功率采样点

function keyOf(c) { return `${c.deviceId}:${c.gunNo}` }

function req(path) {
  return fetch(`${props.apiBase}${path}`).then(async (res) => {
    const json = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(json.error || `HTTP ${res.status}`)
    return json
  })
}

async function loadBase() {
  try {
    const [s, d, c, o] = await Promise.all([
      req(`/api/admin/stations?tenantId=${encodeURIComponent(tenantId.value)}`),
      req(`/api/admin/devices?tenantId=${encodeURIComponent(tenantId.value)}`),
      req('/api/admin/connectors'),
      req(`/api/admin/orders?tenantId=${encodeURIComponent(tenantId.value)}`).catch(() => ({ data: [] })),
    ])
    stations.value = s.data || []
    devices.value = d.data || []
    orders.value = o.data || []
    for (const c0 of (c.data || [])) applyConnector(c0)
    error.value = ''
  } catch (e) {
    error.value = `加载失败：${e.message}`
  }
}

// 用累计电量差分估算瞬时功率；无历史样本时跳过，防止首个样本虚高。
function applyConnector(c) {
  if (!c || !c.deviceId) return
  const key = keyOf(c)
  const now = Date.now()
  const idx = connectors.value.findIndex((x) => keyOf(x) === key)
  if (idx >= 0) connectors.value[idx] = { ...connectors.value[idx], ...c, _ts: now }
  else connectors.value.push({ ...c, _ts: now })

  if (typeof c.energyWh === 'number') {
    const prev = lastMeter.value[key]
    if (prev && c.energyWh > prev.energyWh) {
      const dt = (now - prev.ts) / 1000
      if (dt > 0 && dt < 300) {
        const kw = (c.energyWh - prev.energyWh) * 3.6 / dt
        if (kw >= 0 && kw < 500) {
          const old = powerMap.value[key]?.kw || 0
          powerMap.value = { ...powerMap.value, [key]: { kw: old * 0.6 + kw * 0.4, ts: now } }
        }
      }
    }
    lastMeter.value = { ...lastMeter.value, [key]: { energyWh: c.energyWh, ts: now } }
  }
}

function tick() {
  const now = Date.now()
  const next = {}
  let total = 0
  for (const [key, p] of Object.entries(powerMap.value)) {
    if (now - p.ts > 90000) continue // 90s 无新遥测则视为不再充电
    next[key] = p
    total += p.kw
  }
  powerMap.value = next
  sparkline.value = [...sparkline.value, Math.round(total * 100) / 100].slice(-40)
}

const stationName = computed(() => {
  const m = {}
  for (const s of stations.value) m[s.id] = s.name
  return m
})
const deviceStation = computed(() => {
  const m = {}
  for (const d of devices.value) m[d.deviceId] = d.stationId
  return m
})

const scopedConnectors = computed(() =>
  stationFilter.value ? connectors.value.filter((c) => (deviceStation.value[c.deviceId] || c.stationId) === stationFilter.value) : connectors.value
)

const groups = computed(() => {
  const rows = scopedConnectors.value
  return {
    charging: rows.filter((c) => c.status === 'charging'),
    idle: rows.filter((c) => c.status === 'idle'),
    occupied: rows.filter((c) => c.status === 'occupied'),
    offline: rows.filter((c) => c.status === 'offline' || c.status === 'faulted'),
  }
})

const totalKw = computed(() => {
  let n = 0
  for (const c of groups.value.charging) n += powerMap.value[keyOf(c)]?.kw || 0
  return n
})

const sparkPoints = computed(() => {
  const v = sparkline.value
  if (v.length < 2) return ''
  const max = Math.max(...v, 0.01)
  return v.map((x, i) => `${(i / (v.length - 1)) * 100},${30 - (x / max) * 26}`).join(' ')
}).value

const energy24h = computed(() => {
  const cut = Date.now() - 24 * 3600 * 1000
  return orders.value
    .filter((o) => {
      const t = new Date(o.createdAt).getTime()
      return t >= cut && (!stationFilter.value || o.stationId === stationFilter.value)
    })
    .reduce((n, o) => n + (o.energyUnits || 0) / 10000, 0)
})

const totalGuns = computed(() => scopedConnectors.value.length)
const utilization = computed(() => totalGuns.value ? (groups.value.charging.length / totalGuns.value) * 100 : 0)
const attention = computed(() => groups.value.offline.length)

const columns = [
  { key: 'charging', label: '充电中', cls: 'green', icon: 'M13 2L4.09 13.11a1 1 0 00.77 1.63H11l-1 7.26 8.91-11.11a1 1 0 00-.77-1.63H12l1-7.26z' },
  { key: 'idle', label: '空闲', cls: 'blue', icon: 'M12 8v4l3 3m6-3a9 9 0 11-18 0 9 9 0 0118 0z' },
  { key: 'occupied', label: '插枪占位', cls: 'yellow', icon: 'M9 12l2 2 4-4m6 2a9 9 0 11-18 0 9 9 0 0118 0z' },
  { key: 'offline', label: '离线 / 故障', cls: 'gray', icon: 'M12 8v4m0 4h.01M10.29 3.86L1.82 18a2 2 0 001.71 3h16.94a2 2 0 001.71-3L13.71 3.86a2 2 0 00-3.42 0z' },
]

function energyKwh(c) { return ((c.energyWh || 0) / 1000).toFixed(3) }
function amountYuan(c) { return ((c.amountUnits || 0) / 10000).toFixed(4) }
function gunPlace(c) {
  const sid = deviceStation.value[c.deviceId] || c.stationId
  return `${stationName.value[sid] || sid || '—'} · ${c.deviceId} · ${c.gunNo} 号枪`
}
function ago(c) {
  const t = c._ts || new Date(c.lastSeen || 0).getTime()
  // Zero-value lastSeen (state record never existed) must read "—", not 2000 years.
  if (!t || t < 946684800000) return '—'
  const s = Math.floor((Date.now() - t) / 1000)
  if (s < 60) return `${s} 秒前`
  return `${Math.floor(s / 60)} 分钟前`
}

let es = null
let timer = null
function connectStream() {
  if (typeof EventSource === 'undefined') return
  try {
    es = new EventSource(`${props.apiBase}/api/admin/connector-events`)
    es.onopen = () => { streamStatus.value = 'live' }
    es.onerror = () => { streamStatus.value = 'offline' }
    es.addEventListener('status', (ev) => {
      let msg
      try { msg = JSON.parse(ev.data) } catch { return }
      if (msg?.connector) applyConnector(msg.connector)
    })
  } catch { streamStatus.value = 'offline' }
}

onMounted(() => {
  loadBase()
  connectStream()
  timer = setInterval(tick, 2000)
})
onUnmounted(() => {
  if (es) es.close()
  if (timer) clearInterval(timer)
})
</script>

<template>
  <section>
    <div class="page-header">
      <div>
        <h2 class="page-title">充电实况</h2>
        <p class="page-desc">枪口实时状态与功率总览 · 状态变更经 SSE 推送，功率由累计电量差分估算</p>
      </div>
      <div class="page-actions">
        <button class="btn btn-sm" @click="loadBase">刷新数据</button>
      </div>
    </div>

    <p v-if="error" class="error">{{ error }}</p>

    <!-- 顶部指标条 -->
    <div class="kpi-strip">
      <div class="kpi">
        <div class="kpi-label">当前场站功率</div>
        <div class="kpi-value">{{ totalKw.toFixed(2) }} <span class="kpi-unit">kW</span></div>
        <svg class="spark" viewBox="0 0 100 30" preserveAspectRatio="none" aria-hidden="true">
          <polyline v-if="sparkPoints" :points="sparkPoints" fill="none" stroke="var(--color-success)" stroke-width="1.6" vector-effect="non-scaling-stroke" />
        </svg>
        <div class="kpi-foot">基于电量差分估算，仅充电中枪口计入</div>
      </div>
      <div class="kpi">
        <div class="kpi-label">近24小时充电量</div>
        <div class="kpi-value">{{ energy24h.toFixed(2) }} <span class="kpi-unit">kWh</span></div>
        <div class="kpi-foot">按订单 createdAt 聚合</div>
      </div>
      <div class="kpi" title="按充电枪数 / 在场枪数估算，非额定功率口径">
        <div class="kpi-label">功率利用率 <span class="kpi-est">估算</span></div>
        <div class="kpi-value">{{ utilization.toFixed(2) }}<span class="kpi-unit">%</span></div>
        <div class="kpi-foot">{{ groups.charging.length }} / {{ totalGuns }} 把枪充电中</div>
      </div>
      <div class="kpi" title="后端未上报场站额定功率，暂无数据源">
        <div class="kpi-label">场站容量</div>
        <div class="kpi-value kpi-na">—</div>
        <div class="kpi-foot">设备台账未上报额定功率</div>
      </div>
      <div class="kpi">
        <div class="kpi-label">需关注设备</div>
        <div class="kpi-value">{{ attention }} <span class="kpi-unit">台</span></div>
        <div class="kpi-foot">离线 {{ connectors.filter(c => c.status === 'offline').length }} · 故障 {{ connectors.filter(c => c.status === 'faulted').length }}</div>
      </div>
    </div>

    <!-- 场站筛选 -->
    <div class="filter-bar">
      <div class="filter-item">
        <label class="filter-label">场站</label>
        <select v-model="stationFilter" class="select" style="width: 180px;">
          <option value="">全部场站</option>
          <option v-for="s in stations" :key="s.id" :value="s.id">{{ s.id }} · {{ s.name }}</option>
        </select>
      </div>
      <div class="filter-spacer"></div>
      <span class="status-tag" :class="streamStatus === 'live' ? 'tag-success' : streamStatus === 'connecting' ? 'tag-info' : 'tag-danger'">
        {{ streamStatus === 'live' ? '● 实时推送中' : streamStatus === 'connecting' ? '○ 连接中' : '○ 推送已断开' }}
      </span>
      <span class="filter-meta">{{ totalGuns }} 把枪</span>
    </div>

    <!-- 四列看板 -->
    <div class="board">
      <div v-for="col in columns" :key="col.key" class="board-col" :class="col.cls">
        <div class="col-head">
          <span class="col-icon"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path :d="col.icon" /></svg></span>
          <span class="col-count">{{ groups[col.key].length }}<small>台</small></span>
          <span class="col-label">{{ col.label }}</span>
          <button class="col-toggle" @click="expanded[col.key] = !expanded[col.key]">
            {{ expanded[col.key] ? '收起' : '展开' }} <span>{{ expanded[col.key] ? '⌃' : '⌄' }}</span>
          </button>
        </div>

        <div v-if="expanded[col.key]" class="col-body">
          <div v-for="c in groups[col.key]" :key="keyOf(c)" class="gun-card">
            <div class="card-top">
              <span class="card-time">{{ col.key === 'charging' ? '实时上报' : '最近上报' }} {{ ago(c) }}</span>
              <span class="status-tag" :class="col.key === 'charging' ? 'tag-success' : col.key === 'idle' ? 'tag-info' : col.key === 'occupied' ? 'tag-warning' : 'tag-danger'">
                {{ col.key === 'charging' ? '充电中' : col.key === 'idle' ? '待机' : col.key === 'occupied' ? '占位' : c.status === 'faulted' ? '故障' : '离线' }}
              </span>
            </div>

            <div class="card-main">
              <div class="card-id" title="后端未上报车牌，以设备号作为标识">{{ c.deviceId }}</div>
              <div class="card-soc" title="后端未上报 SOC">SOC <b>—</b></div>
            </div>

            <div class="card-line">
              <span title="后端未上报预计充满时间">充满剩余 <b>—</b></span>
              <span>已充 <b>{{ energyKwh(c) }}</b> kWh</span>
            </div>
            <div class="card-place">{{ gunPlace(c) }}</div>
            <div class="card-foot">
              <span class="card-amt">金额 {{ amountYuan(c) }}</span>
              <button v-if="c.transactionId" class="btn btn-text btn-sm" @click="emit('view-order')">查看订单</button>
              <span v-else class="dim small">无交易</span>
            </div>
          </div>

          <div v-if="!groups[col.key].length" class="col-empty">暂无{{ col.label }}设备</div>
        </div>
      </div>
    </div>
  </section>
</template>

<style scoped>
/* 顶部指标条 */
.kpi-strip {
  display: grid;
  grid-template-columns: repeat(5, 1fr);
  background: var(--color-bg-card);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-sm);
  padding: 18px 0;
  margin-bottom: 16px;
}
.kpi { padding: 0 20px; border-right: 1px solid var(--color-divider); position: relative; min-height: 72px; }
.kpi:last-child { border-right: none; }
.kpi-label { font-size: 12px; color: var(--color-text-placeholder); margin-bottom: 8px; }
.kpi-est { font-size: 10px; color: var(--color-warning-hover); background: var(--color-warning-light); padding: 1px 5px; border-radius: 8px; margin-left: 4px; }
.kpi-value { font-size: 22px; font-weight: 700; color: var(--color-text-primary); line-height: 1.2; font-variant-numeric: tabular-nums; }
.kpi-unit { font-size: 13px; font-weight: 500; color: var(--color-text-secondary); margin-left: 2px; }
.kpi-na { color: var(--color-text-disabled); }
.kpi-foot { font-size: 11px; color: var(--color-text-placeholder); margin-top: 6px; }
.spark { width: 100%; height: 30px; margin-top: 2px; display: block; }

/* 四列看板 */
.board { display: grid; grid-template-columns: repeat(4, 1fr); gap: 16px; align-items: start; }
.board-col { border-radius: var(--radius-lg); padding: 14px; box-shadow: var(--shadow-sm); min-height: 420px; }
.board-col.green { background: linear-gradient(160deg, #a7e8c4 0%, #c9f0db 45%, #e3f8ed 100%); }
.board-col.blue { background: linear-gradient(160deg, #a9c9f2 0%, #c9dcf8 45%, #e6effc 100%); }
.board-col.yellow { background: linear-gradient(160deg, #f6dc86 0%, #f9e8ae 45%, #fdf5d9 100%); }
.board-col.gray { background: linear-gradient(160deg, #b9bdc6 0%, #d2d5db 45%, #e8eaee 100%); }

.col-head { display: flex; align-items: center; gap: 8px; margin-bottom: 12px; }
.col-icon { width: 26px; height: 26px; flex: none; display: flex; align-items: center; justify-content: center; border-radius: var(--radius-sm); background: rgba(255,255,255,0.55); color: var(--color-text-primary); }
.col-icon svg { width: 16px; height: 16px; }
.col-count { font-size: 20px; font-weight: 700; color: var(--color-text-primary); line-height: 1; font-variant-numeric: tabular-nums; }
.col-count small { font-size: 12px; font-weight: 500; margin-left: 2px; }
.col-label { font-size: 13px; color: var(--color-text-secondary); }
.col-toggle { margin-left: auto; background: rgba(255,255,255,0.6); border: none; border-radius: var(--radius-sm); padding: 4px 8px; font-size: 11px; color: var(--color-text-secondary); cursor: pointer; transition: background 0.2s ease; }
.col-toggle:hover { background: #fff; }

.col-body { display: flex; flex-direction: column; gap: 10px; }
.gun-card { background: #fff; border-radius: var(--radius-md); padding: 12px 14px; box-shadow: var(--shadow-sm); }
.card-top { display: flex; align-items: center; justify-content: space-between; margin-bottom: 10px; }
.card-time { font-size: 11px; color: var(--color-text-placeholder); }
.card-main { display: flex; align-items: baseline; justify-content: space-between; gap: 8px; margin-bottom: 10px; }
.card-id { font-size: 13px; font-weight: 600; color: var(--color-text-primary); font-family: ui-monospace, SFMono-Regular, Menlo, monospace; overflow: hidden; text-overflow: ellipsis; }
.card-soc { font-size: 11px; color: var(--color-text-placeholder); white-space: nowrap; }
.card-soc b { color: var(--color-text-disabled); font-size: 13px; }
.card-line { display: flex; justify-content: space-between; font-size: 11px; color: var(--color-text-secondary); margin-bottom: 6px; }
.card-line b { font-variant-numeric: tabular-nums; color: var(--color-text-primary); }
.card-place { font-size: 11px; color: var(--color-text-placeholder); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.card-foot { display: flex; align-items: center; justify-content: space-between; margin-top: 8px; padding-top: 8px; border-top: 1px solid var(--color-divider); }
.card-amt { font-size: 11px; color: var(--color-text-secondary); font-variant-numeric: tabular-nums; }
.col-empty { text-align: center; color: rgba(26,31,54,0.45); font-size: 12px; padding: 48px 0; }
</style>
