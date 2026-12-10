<script setup>
import { ref, computed, onMounted, onUnmounted } from 'vue'

const props = defineProps({ apiBase: String })
const tenantId = ref('T1')
const stations = ref([])
const devices = ref([])
const liveStates = ref([])
const heartbeats = ref([])
const error = ref('')
const notice = ref('')
const activeStation = ref('')
const streamStatus = ref('connecting') // connecting | live | offline

// new station form
const stForm = ref({ id: '', name: '', timezone: 'Asia/Shanghai' })
// new device form
const dvForm = ref({ deviceId: '', stationId: '', gunCount: 2, defaultUserId: 'U1' })

function req(path, opts) {
  return fetch(`${props.apiBase}${path}`, opts).then(async (res) => {
    const json = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(json.error || `HTTP ${res.status}`)
    return json
  })
}

async function loadAll() {
  try {
    const q = `?tenantId=${encodeURIComponent(tenantId.value)}`
    const [s, d, c, h] = await Promise.all([
      req(`/api/admin/stations${q}`),
      req(`/api/admin/devices${q}`),
      req('/api/admin/connectors').catch(() => ({ data: [] })),
      req('/api/admin/heartbeats').catch(() => ({ data: [] })),
    ])
    stations.value = s.data || []
    devices.value = d.data || []
    liveStates.value = c.data || []
    heartbeats.value = h.data || []
    error.value = ''
  } catch (e) {
    error.value = `加载失败：${e.message}`
  }
}

async function createStation() {
  notice.value = ''
  try {
    const body = { ...stForm.value, tenantId: tenantId.value }
    await req('/api/admin/stations', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    })
    notice.value = `场站 ${stForm.value.id} 已创建`
    stForm.value = { id: '', name: '', timezone: 'Asia/Shanghai' }
    await loadAll()
  } catch (e) {
    error.value = `创建场站失败：${e.message}`
  }
}

async function createDevice() {
  notice.value = ''
  try {
    const body = { ...dvForm.value, tenantId: tenantId.value }
    await req('/api/admin/devices', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    })
    notice.value = `设备 ${dvForm.value.deviceId} 已登记`
    dvForm.value = { deviceId: '', stationId: '', gunCount: 2, defaultUserId: 'U1' }
    await loadAll()
  } catch (e) {
    error.value = `登记设备失败：${e.message}`
  }
}

// Live state lookup: deviceId:gun -> state
const stateMap = computed(() => {
  const m = {}
  for (const s of liveStates.value) m[`${s.deviceId}:${s.gunNo}`] = s
  return m
})

// Heartbeat counters keyed by device:gun, independent of connector state TTL.
const heartbeatMap = computed(() => {
  const m = {}
  for (const h of heartbeats.value) m[`${h.deviceId}:${h.gunNo}`] = h
  return m
})

function timeAgo(t) {
  if (!t || t.startsWith('0001')) return '—'
  const ms = Date.now() - new Date(t).getTime()
  if (ms < 0) return '刚刚'
  const sec = Math.floor(ms / 1000)
  if (sec < 60) return `${sec}秒前`
  const min = Math.floor(sec / 60)
  if (min < 60) return `${min}分钟前`
  return `${Math.floor(min / 60)}小时前`
}

const filteredDevices = computed(() =>
  activeStation.value ? devices.value.filter((d) => d.stationId === activeStation.value) : devices.value
)

function gunsOf(d) {
  const out = []
  for (let g = 1; g <= (d.gunCount || 1); g++) {
    out.push({
      gun: g,
      st: stateMap.value[`${d.deviceId}:${g}`],
      hb: heartbeatMap.value[`${d.deviceId}:${g}`],
    })
  }
  return out
}

function statusClass(st) {
  if (!st) return 'unknown'
  return st.status || 'unknown'
}

const statusText = { charging: '充电中', occupied: '占位(已插枪)', idle: '空闲', offline: '离线', faulted: '故障', unknown: '未上报' }

function tagClass(s) {
  return { charging: 'tag-success', idle: 'tag-muted', occupied: 'tag-warning', faulted: 'tag-danger', offline: 'tag-warning', unknown: 'tag-muted' }[s] || 'tag-muted'
}

// Live connector status via SSE. The dev proxy injects the API key, so the
// browser stays same-origin; EventSource reconnects automatically on drop.
let eventSource = null
function connectStream() {
  if (typeof EventSource === 'undefined') return
  try {
    eventSource = new EventSource(`${props.apiBase}/api/admin/connector-events`)
    eventSource.onopen = () => { streamStatus.value = 'live' }
    eventSource.onerror = () => { streamStatus.value = 'offline' } // auto-retry by EventSource
    eventSource.addEventListener('status', (ev) => {
      let msg
      try { msg = JSON.parse(ev.data) } catch { return }
      const c = msg.connector
      if (!c || !c.deviceId) return
      const idx = liveStates.value.findIndex(
        (s) => s.deviceId === c.deviceId && s.gunNo === c.gunNo)
      if (idx >= 0) liveStates.value[idx] = c
      else liveStates.value.push(c)
    })
  } catch {
    streamStatus.value = 'offline'
  }
}

onMounted(() => {
  loadAll()
  connectStream()
})
onUnmounted(() => {
  if (eventSource) eventSource.close()
})
</script>

<template>
  <section>
    <div class="page-header">
      <div>
        <h2 class="page-title">场站与设备</h2>
        <p class="page-desc">场站与枪头台账是计费依据，账单按设备号反查所属租户与场站；状态通过 SSE 实时推送</p>
      </div>
      <div class="page-actions">
        <button class="btn btn-sm" @click="loadAll">刷新数据</button>
      </div>
    </div>

    <div class="stat-grid">
      <div class="stat-card">
        <div class="stat-icon blue"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M17.657 16.657L13.414 20.9a2 2 0 01-2.828 0l-4.243-4.243a8 8 0 1111.314 0zM15 11a3 3 0 11-6 0 3 3 0 016 0z" /></svg></div>
        <div><div class="stat-value">{{ stations.length }}</div><div class="stat-label">场站</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon purple"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M5 20h14M6 20V8l6-4 6 4v12M9 12h6M9 16h6" /></svg></div>
        <div><div class="stat-value">{{ devices.length }}</div><div class="stat-label">设备</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon green"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M13 2L4.09 13.11a1 1 0 00.77 1.63H11l-1 7.26 8.91-11.11a1 1 0 00-.77-1.63H12l1-7.26z" /></svg></div>
        <div><div class="stat-value">{{ devices.reduce((n, d) => n + (d.gunCount || 1), 0) }}</div><div class="stat-label">充电枪</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon orange"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M4.318 6.318a4.5 4.5 0 000 6.364L12 20.364l7.682-7.682a4.5 4.5 0 00-6.364-6.364L12 7.636l-1.318-1.318a4.5 4.5 0 00-6.364 0z" /></svg></div>
        <div><div class="stat-value">{{ liveStates.filter(s => s.status === 'charging').length }}</div><div class="stat-label">充电中</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon red"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 8v4m0 4h.01M10.29 3.86L1.82 18a2 2 0 001.71 3h16.94a2 2 0 001.71-3L13.71 3.86a2 2 0 00-3.42 0z" /></svg></div>
        <div><div class="stat-value">{{ liveStates.filter(s => s.status === 'faulted').length }}</div><div class="stat-label">故障枪</div></div>
      </div>
    </div>

    <p v-if="error" class="error">{{ error }}</p>
    <p v-if="notice" class="notice">{{ notice }}</p>

    <div class="filter-bar">
      <div class="filter-item">
        <label class="filter-label">租户 ID</label>
        <input v-model="tenantId" class="input input-narrow" @change="loadAll" />
      </div>
      <span class="status-tag" :class="streamStatus === 'live' ? 'tag-success' : streamStatus === 'connecting' ? 'tag-info' : 'tag-danger'">
        {{ streamStatus === 'live' ? '● 实时连接' : streamStatus === 'connecting' ? '○ 连接中' : '○ 已断开' }}
      </span>
      <div class="filter-spacer"></div>
      <span class="filter-meta">{{ stations.length }} 个场站 · {{ devices.length }} 台设备</span>
    </div>

    <div class="cols">
      <div class="card">
        <div class="card-head">
          <span class="card-title">场站列表（{{ stations.length }}）</span>
          <span class="card-subtitle">点击行筛选设备</span>
        </div>
        <div class="table-wrap">
          <table class="mini">
            <thead><tr><th>ID</th><th>名称</th><th>时区</th><th class="text-right">设备</th></tr></thead>
            <tbody>
              <tr v-for="s in stations" :key="s.id"
                  :class="{ sel: activeStation === s.id }" @click="activeStation = activeStation === s.id ? '' : s.id">
                <td class="mono">{{ s.id }}</td>
                <td>{{ s.name }}</td>
                <td class="dim">{{ s.timezone }}</td>
                <td class="text-right">{{ devices.filter((d) => d.stationId === s.id).length }}</td>
              </tr>
              <tr v-if="!stations.length"><td colspan="4" class="empty-cell">暂无场站</td></tr>
            </tbody>
          </table>
        </div>

        <h4 class="sub-title">新建场站</h4>
        <div class="form">
          <input v-model="stForm.id" class="input" placeholder="场站 ID，如 S2" />
          <input v-model="stForm.name" class="input" placeholder="名称" />
          <input v-model="stForm.timezone" class="input" placeholder="Asia/Shanghai" />
          <button class="btn btn-sm btn-primary" :disabled="!stForm.id || !stForm.name" @click="createStation">创建</button>
        </div>
      </div>

      <div class="card">
        <div class="card-head">
          <span class="card-title">设备列表（{{ filteredDevices.length }}）</span>
          <span class="card-subtitle">{{ activeStation ? '场站 ' + activeStation : '全部场站' }}</span>
        </div>
        <div class="table-wrap">
          <table class="mini">
            <thead><tr><th>设备号</th><th>场站</th><th>协议</th><th>枪 / 心跳</th><th>默认用户</th></tr></thead>
            <tbody>
              <tr v-for="d in filteredDevices" :key="d.deviceId">
                <td class="mono">{{ d.deviceId }}</td>
                <td class="dim">{{ d.stationId }}</td>
                <td class="dim">{{ d.protocol }}</td>
                <td>
                  <div v-for="g in gunsOf(d)" :key="g.gun" class="gun-row">
                    <span class="status-tag" :class="tagClass(statusClass(g.st))">
                      {{ g.gun }}·{{ statusText[statusClass(g.st)] }}
                    </span>
                    <span class="hb" :title="g.hb ? `最近心跳 ${timeAgo(g.hb.lastHeartbeat)}` : '尚未收到心跳'">
                      ♥ {{ g.hb?.count ?? 0 }}<span v-if="g.hb?.faultCount" class="fault"> / 故障 {{ g.hb.faultCount }}</span>
                    </span>
                  </div>
                </td>
                <td class="dim">{{ d.defaultUserId || '—' }}</td>
              </tr>
              <tr v-if="!filteredDevices.length"><td colspan="5" class="empty-cell">暂无设备</td></tr>
            </tbody>
          </table>
        </div>

        <h4 class="sub-title">登记设备</h4>
        <div class="form">
          <input v-model="dvForm.deviceId" class="input" placeholder="设备号，如 55031412782305" />
          <select v-model="dvForm.stationId" class="select">
            <option value="">选择场站</option>
            <option v-for="s in stations" :key="s.id" :value="s.id">{{ s.id }} · {{ s.name }}</option>
          </select>
          <input v-model.number="dvForm.gunCount" type="number" min="1" class="input input-narrow" placeholder="枪数" />
          <input v-model="dvForm.defaultUserId" class="input input-narrow" placeholder="默认钱包用户" />
          <button class="btn btn-sm btn-primary" :disabled="!dvForm.deviceId || !dvForm.stationId" @click="createDevice">登记</button>
        </div>
      </div>
    </div>
  </section>
</template>

<style scoped>
.cols { display: grid; grid-template-columns: 1fr 1fr; gap: 16px; }
.sub-title { font-size: 13px; font-weight: 600; color: var(--color-text-primary); margin: 20px 0 12px; padding-top: 16px; border-top: 1px solid var(--color-divider); }
.mini { width: 100%; border-collapse: collapse; font-size: 12px; }
.mini th { background: var(--color-table-head); color: var(--color-text-secondary); font-weight: 600; padding: 10px 12px; border-bottom: 1px solid var(--color-divider); white-space: nowrap; }
.mini td { padding: 10px 12px; border-bottom: 1px solid var(--color-divider); }
.mini tbody tr:last-child td { border-bottom: none; }
.mini tbody tr:hover { background: var(--color-row-hover); }
.mini tbody tr.sel { background: var(--color-primary-lighter); cursor: pointer; }
.mini tbody tr.sel:hover { background: rgba(59, 130, 246, 0.12); }
.form { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
.form .input { flex: 1; min-width: 120px; }
.form .input-narrow { flex: none; width: 90px; }
.gun-row { display: flex; align-items: center; gap: 8px; margin-bottom: 5px; }
.hb { font-size: 11px; color: var(--color-text-placeholder); font-variant-numeric: tabular-nums; white-space: nowrap; }
.fault { color: var(--color-danger); }
</style>
