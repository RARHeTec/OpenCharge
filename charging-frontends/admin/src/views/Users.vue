<script setup>
import { ref, computed, onMounted } from 'vue'

const props = defineProps({ apiBase: String })
const emit = defineEmits(['view-orders'])

const tenantId = ref('T1')
const orders = ref([])
const payments = ref([])
const error = ref('')
const loading = ref(false)
const keyword = ref('')
const statusFilter = ref('all')
const sortBy = ref('recent')
const selected = ref(null)

const UNKNOWN = '未关联用户'

/* ---------- 金额：scale=4 定点整数（1 = 0.0001 元），全程整数运算，禁浮点 ---------- */
function parseMoney4(v) {
  if (v == null) return 0
  const s = String(v).trim()
  if (!s || s === '—') return 0
  const neg = s[0] === '-'
  const body = neg ? s.slice(1) : s
  const [ip, fp = ''] = body.split('.')
  const frac = (fp + '0000').slice(0, 4)
  const units = (Number(ip || '0') || 0) * 10000 + (Number(frac) || 0)
  return neg ? -units : units
}
function fmtMoney4(units) {
  const neg = units < 0
  const v = Math.abs(units)
  return (neg ? '-' : '') + Math.floor(v / 10000) + '.' + String(v % 10000).padStart(4, '0')
}
function fmtYuan2(units) {
  const neg = units < 0
  const v = Math.abs(units)
  const cents = Math.floor((v + 50) / 100) // half-up，整数运算
  return (neg ? '-' : '') + Math.floor(cents / 100) + '.' + String(cents % 100).padStart(2, '0')
}
function fmtEnergy(units) { // kWh，scale=4
  const v = Number(units) || 0
  return Math.floor(v / 10000) + '.' + String(v % 10000).padStart(4, '0')
}
function fmtTime(t) {
  if (!t || String(t).startsWith('0001')) return '—'
  const d = new Date(t)
  if (isNaN(d.getTime())) return '—'
  const p = (n) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}
function timeAgo(t) {
  if (!t || String(t).startsWith('0001')) return '—'
  const ms = Date.now() - new Date(t).getTime()
  if (isNaN(ms)) return '—'
  if (ms < 0) return '刚刚'
  const s = Math.floor(ms / 1000)
  if (s < 60) return `${s} 秒前`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m} 分钟前`
  const h = Math.floor(m / 60)
  if (h < 24) return `${h} 小时前`
  return `${Math.floor(h / 24)} 天前`
}
function setJoin(s) {
  const arr = [...s]
  return arr.length ? arr.join('、') : '—'
}

/* ---------- 数据加载：只用现有 admin 接口，不编造用户档案 ---------- */
function req(path) {
  return fetch(`${props.apiBase}${path}`).then(async (res) => {
    const json = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(json.error || `HTTP ${res.status}`)
    return json
  })
}
async function load() {
  loading.value = true
  try {
    const q = `?tenantId=${encodeURIComponent(tenantId.value)}`
    const [o, p] = await Promise.all([
      req(`/api/admin/orders${q}`),
      req(`/api/admin/payments${q}`).catch(() => ({ data: [] })),
    ])
    orders.value = o.data || []
    payments.value = p.data || []
    error.value = ''
  } catch (e) {
    error.value = `加载失败：${e.message}`
  } finally {
    loading.value = false
  }
}
onMounted(load)

/* ---------- 以 userId 为主键聚合订单 + 充值记录 ---------- */
const users = computed(() => {
  const map = new Map()
  const ensure = (id) => {
    let u = map.get(id)
    if (!u) {
      u = {
        id,
        orderCount: 0, completed: 0, exceptions: 0, offline: 0,
        energyUnits: 0, chargeUnits: 0, platformUnits: 0,
        rechargeUnits: 0, refundUnits: 0,
        firstAt: '', lastAt: '',
        stations: new Set(), devices: new Set(),
        orders: [], payments: [],
      }
      map.set(id, u)
    }
    return u
  }
  for (const o of orders.value) {
    const u = ensure(o.userId || UNKNOWN)
    u.orderCount += 1
    if (o.state === 'completed') u.completed += 1
    if (o.state === 'exception') u.exceptions += 1
    if (o.offline) u.offline += 1
    u.energyUnits += Number(o.energyUnits) || 0
    u.chargeUnits += parseMoney4(o.chargeAmount)
    u.platformUnits += parseMoney4(o.platformAmount)
    if (o.stationId) u.stations.add(o.stationId)
    if (o.deviceId) u.devices.add(o.deviceId)
    const t = o.createdAt || ''
    if (t && (!u.firstAt || t < u.firstAt)) u.firstAt = t
    if (t && (!u.lastAt || t > u.lastAt)) u.lastAt = t
    u.orders.push(o)
  }
  for (const p of payments.value) {
    const u = ensure(p.userId || UNKNOWN)
    // amountCents 单位是「分」，1 分 = 100 个 scale=4 单位（0.01 元）
    u.rechargeUnits += (Number(p.amountCents) || 0) * 100
    u.refundUnits += (Number(p.refundedCents) || 0) * 100
    u.payments.push(p)
  }
  return [...map.values()]
})

const WEEK = 7 * 24 * 3600 * 1000
function statusOf(u) {
  const last = u.lastAt ? new Date(u.lastAt).getTime() : 0
  const recent = last > 0 && Date.now() - last < WEEK
  if (u.exceptions > 0) return { key: 'attention', label: '需关注', cls: 'tag-warning' }
  if (recent) return { key: 'active', label: '活跃', cls: 'tag-success' }
  return { key: 'dormant', label: '沉默', cls: 'tag-muted' }
}

const summary = computed(() => {
  const list = users.value
  return {
    total: list.length,
    active: list.filter((u) => statusOf(u).key === 'active').length,
    attention: list.filter((u) => statusOf(u).key === 'attention').length,
    charge: list.reduce((n, u) => n + u.chargeUnits, 0),
    recharge: list.reduce((n, u) => n + u.rechargeUnits - u.refundUnits, 0),
    orders: list.reduce((n, u) => n + u.orderCount, 0),
  }
})

const filtered = computed(() => {
  const kw = keyword.value.trim().toLowerCase()
  let list = users.value.filter((u) => {
    if (statusFilter.value !== 'all' && statusOf(u).key !== statusFilter.value) return false
    if (!kw) return true
    if (u.id.toLowerCase().includes(kw)) return true
    return [...u.stations].some((s) => String(s).toLowerCase().includes(kw)) ||
      [...u.devices].some((d) => String(d).toLowerCase().includes(kw))
  })
  list = list.slice().sort((a, b) => {
    if (sortBy.value === 'spend') return b.chargeUnits - a.chargeUnits
    if (sortBy.value === 'orders') return b.orderCount - a.orderCount
    if (sortBy.value === 'recharge') return (b.rechargeUnits - b.refundUnits) - (a.rechargeUnits - a.refundUnits)
    return (b.lastAt || '').localeCompare(a.lastAt || '')
  })
  return list
})

/* ---------- 视图辅助 ---------- */
const AVATAR_COLORS = ['blue', 'green', 'purple', 'orange', 'pink']
function avatarColor(id) {
  let h = 0
  for (let i = 0; i < id.length; i++) h = (h * 31 + id.charCodeAt(i)) >>> 0
  return AVATAR_COLORS[h % AVATAR_COLORS.length]
}
function initial(id) {
  return id === UNKNOWN ? '?' : (id.trim().charAt(0).toUpperCase() || '?')
}
const detailOrders = computed(() => selected.value
  ? selected.value.orders.slice().sort((a, b) => (b.createdAt || '').localeCompare(a.createdAt || '')).slice(0, 10)
  : [])
const detailPayments = computed(() => selected.value ? selected.value.payments.slice() : [])

function exportCsv() {
  const head = ['用户ID', '状态', '订单数', '已完成', '异常单', '累计电量(kWh)', '累计实收(元)', '充值净额(元)', '首次出现', '最近活跃', '关联场站']
  const lines = filtered.value.map((u) => [
    u.id, statusOf(u).label, u.orderCount, u.completed, u.exceptions,
    fmtEnergy(u.energyUnits), fmtMoney4(u.chargeUnits), fmtMoney4(u.rechargeUnits - u.refundUnits),
    fmtTime(u.firstAt), fmtTime(u.lastAt), [...u.stations].join(' '),
  ])
  const csv = '\ufeff' + [head, ...lines]
    .map((r) => r.map((c) => `"${String(c).replace(/"/g, '""')}"`).join(','))
    .join('\r\n')
  const url = URL.createObjectURL(new Blob([csv], { type: 'text/csv;charset=utf-8' }))
  const a = document.createElement('a')
  a.href = url
  a.download = `opencharge-users-${tenantId.value}-${new Date().toISOString().slice(0, 10)}.csv`
  a.click()
  URL.revokeObjectURL(url)
}
function gotoOrders() {
  selected.value = null
  emit('view-orders')
}
</script>

<template>
  <section>
    <div class="page-header">
      <div>
        <h2 class="page-title">用户管理</h2>
        <p class="page-desc">以充电订单与充值记录中的 userId 为主键聚合的用户视图，所有数值均为真实业务数据</p>
      </div>
      <div class="page-actions">
        <button class="btn btn-sm" :disabled="!filtered.length" @click="exportCsv">导出 CSV</button>
        <button class="btn btn-sm btn-primary" :disabled="loading" @click="load">{{ loading ? '加载中…' : '刷新数据' }}</button>
      </div>
    </div>

    <div class="info-banner">
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z" /><path d="M12 8v4m0 4h.01" /></svg>
      <div>
        <strong>数据口径</strong>：当前后端尚无独立的用户档案接口，本页由 <code>GET /api/admin/orders</code> 与 <code>GET /api/admin/payments</code> 聚合而成，统计范围受这两个接口的分页上限约束（订单默认最近 50 条）。
        昵称、手机号、注册渠道、钱包余额等档案字段后端未上报，统一显示「—」；用户的启用 / 禁用与资料编辑需要先补齐 admin 用户接口后才能提供。
      </div>
    </div>

    <div class="stat-grid">
      <div class="stat-card">
        <div class="stat-icon blue"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M17 21v-2a4 4 0 00-4-4H5a4 4 0 00-4 4v2M9 11a4 4 0 100-8 4 4 0 000 8zM23 21v-2a4 4 0 00-3-3.87M16 3.13a4 4 0 010 7.75" /></svg></div>
        <div><div class="stat-value">{{ summary.total }}</div><div class="stat-label">关联用户</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon green"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M22 11.08V12a10 10 0 11-5.93-9.14M22 4L12 14.01l-3-3" /></svg></div>
        <div><div class="stat-value">{{ summary.active }}</div><div class="stat-label">活跃用户（7天）</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon orange"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 8v4m0 4h.01M10.29 3.86L1.82 18a2 2 0 001.71 3h16.94a2 2 0 001.71-3L13.71 3.86a2 2 0 00-3.42 0z" /></svg></div>
        <div><div class="stat-value">{{ summary.attention }}</div><div class="stat-label">需关注用户</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon purple"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 1v22M17 5H9.5a3.5 3.5 0 000 7h5a3.5 3.5 0 010 7H6" /></svg></div>
        <div><div class="stat-value amount">¥ {{ fmtYuan2(summary.charge) }}</div><div class="stat-label">累计实收</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon red"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M3 10h18M7 15h1m4 0h1m-7 4h12a3 3 0 003-3V8a3 3 0 00-3-3H6a3 3 0 00-3 3v8a3 3 0 003 3z" /></svg></div>
        <div><div class="stat-value amount">¥ {{ fmtYuan2(summary.recharge) }}</div><div class="stat-label">充值净额</div></div>
      </div>
    </div>

    <p v-if="error" class="error">{{ error }}</p>

    <div class="filter-bar">
      <div class="filter-item">
        <label class="filter-label">租户 ID</label>
        <input v-model="tenantId" class="input input-narrow" @change="load" />
      </div>
      <div class="filter-item">
        <label class="filter-label">关键词</label>
        <input v-model="keyword" class="input input-wide" placeholder="用户 ID / 场站 / 设备" />
      </div>
      <div class="filter-item">
        <label class="filter-label">用户状态</label>
        <select v-model="statusFilter" class="select">
          <option value="all">全部</option>
          <option value="active">活跃</option>
          <option value="attention">需关注</option>
          <option value="dormant">沉默</option>
        </select>
      </div>
      <div class="filter-item">
        <label class="filter-label">排序</label>
        <select v-model="sortBy" class="select">
          <option value="recent">最近活跃</option>
          <option value="spend">累计消费</option>
          <option value="orders">订单数</option>
          <option value="recharge">充值净额</option>
        </select>
      </div>
      <div class="filter-spacer"></div>
      <span class="filter-meta">共 {{ filtered.length }} / {{ users.length }} 位用户 · {{ orders.length }} 条订单 · {{ payments.length }} 条充值记录</span>
    </div>

    <div class="card">
      <div class="card-head">
        <span class="card-title">用户列表</span>
        <span class="card-subtitle">点击「查看详情」查看该用户的订单与充值明细</span>
      </div>
      <div class="table-wrap">
        <table class="data-table">
          <thead>
            <tr>
              <th style="min-width: 190px;">用户 ID</th>
              <th>状态</th>
              <th class="text-right">订单 / 异常</th>
              <th class="text-right">累计电量</th>
              <th class="text-right">累计实收</th>
              <th class="text-right">充值净额</th>
              <th>最近活跃</th>
              <th>关联场站</th>
              <th class="text-right">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="u in filtered" :key="u.id">
              <td>
                <div class="user-cell">
                  <span class="avatar-sm" :class="avatarColor(u.id)">{{ initial(u.id) }}</span>
                  <span class="mono user-id" :title="u.id">{{ u.id }}</span>
                </div>
              </td>
              <td><span class="status-tag" :class="statusOf(u).cls">{{ statusOf(u).label }}</span></td>
              <td class="text-right">
                <span class="amount">{{ u.orderCount }}</span>
                <span v-if="u.exceptions" class="danger-num"> / {{ u.exceptions }}</span>
                <span v-else class="dim"> / 0</span>
              </td>
              <td class="amount text-right">{{ fmtEnergy(u.energyUnits) }} <span class="unit">kWh</span></td>
              <td class="amount text-right">¥ {{ fmtMoney4(u.chargeUnits) }}</td>
              <td class="amount text-right">¥ {{ fmtMoney4(u.rechargeUnits - u.refundUnits) }}</td>
              <td>
                <div class="time-cell">{{ fmtTime(u.lastAt) }}</div>
                <div class="time-sub">{{ timeAgo(u.lastAt) }}</div>
              </td>
              <td class="small dim" :title="setJoin(u.stations)">{{ setJoin(u.stations) }}</td>
              <td class="text-right"><button class="btn btn-sm btn-text" @click="selected = u">查看详情</button></td>
            </tr>
            <tr v-if="!filtered.length"><td colspan="9" class="empty-cell">{{ error ? '数据加载失败' : '没有符合条件的用户' }}</td></tr>
          </tbody>
        </table>
      </div>
    </div>

    <!-- 用户详情弹窗 -->
    <div v-if="selected" class="modal-mask" @click.self="selected = null">
      <div class="modal user-modal">
        <div class="modal-head">
          <div class="modal-title">
            <span class="avatar-sm" :class="avatarColor(selected.id)">{{ initial(selected.id) }}</span>
            <span class="mono">{{ selected.id }}</span>
            <span class="status-tag" :class="statusOf(selected).cls">{{ statusOf(selected).label }}</span>
          </div>
          <button class="modal-close" @click="selected = null">×</button>
        </div>
        <div class="modal-body">
          <div class="detail-stats">
            <div class="detail-stat"><span>订单数</span><b class="amount">{{ selected.orderCount }}</b></div>
            <div class="detail-stat"><span>已完成 / 异常</span><b class="amount">{{ selected.completed }} / {{ selected.exceptions }}</b></div>
            <div class="detail-stat"><span>累计电量</span><b class="amount">{{ fmtEnergy(selected.energyUnits) }} <i>kWh</i></b></div>
            <div class="detail-stat"><span>累计实收</span><b class="amount">¥ {{ fmtMoney4(selected.chargeUnits) }}</b></div>
            <div class="detail-stat"><span>充值净额</span><b class="amount">¥ {{ fmtMoney4(selected.rechargeUnits - selected.refundUnits) }}</b></div>
          </div>

          <div class="meta-grid">
            <div><span>首次出现</span><b>{{ fmtTime(selected.firstAt) }}</b></div>
            <div><span>最近活跃</span><b>{{ fmtTime(selected.lastAt) }}（{{ timeAgo(selected.lastAt) }}）</b></div>
            <div><span>关联场站</span><b>{{ setJoin(selected.stations) }}</b></div>
            <div><span>关联设备</span><b>{{ setJoin(selected.devices) }}</b></div>
            <div><span>离线补单</span><b>{{ selected.offline }} 单</b></div>
            <div><span>平台计费金额</span><b class="amount">¥ {{ fmtMoney4(selected.platformUnits) }}</b></div>
            <div class="span-2">
              <span>昵称 / 手机号 / 注册渠道 / 钱包余额</span>
              <b class="dim" title="后端未提供 admin 用户档案接口">— 后端未提供</b>
            </div>
          </div>

          <h4 class="sub-title">最近订单（最多 10 条）</h4>
          <table class="mini-table">
            <thead><tr><th>交易流水号</th><th>状态</th><th>设备 / 枪</th><th class="text-right">电量</th><th class="text-right">实收</th><th>创建时间</th></tr></thead>
            <tbody>
              <tr v-for="o in detailOrders" :key="o.transactionId">
                <td class="mono" :title="o.transactionId">{{ String(o.transactionId).slice(0, 16) }}…</td>
                <td><span class="status-tag" :class="o.state === 'completed' ? 'tag-success' : o.state === 'exception' ? 'tag-danger' : 'tag-info'">{{ o.state }}</span></td>
                <td class="small">{{ o.deviceId }} / {{ o.gunNo }}</td>
                <td class="amount text-right">{{ fmtEnergy(o.energyUnits) }}</td>
                <td class="amount text-right">{{ o.chargeAmount }}</td>
                <td class="small dim">{{ fmtTime(o.createdAt) }}</td>
              </tr>
              <tr v-if="!detailOrders.length"><td colspan="6" class="empty-cell">该用户暂无订单记录</td></tr>
            </tbody>
          </table>

          <h4 class="sub-title">充值与退款记录</h4>
          <table class="mini-table">
            <thead><tr><th>商户订单号</th><th>来源</th><th>状态</th><th class="text-right">金额</th><th class="text-right">已退款</th></tr></thead>
            <tbody>
              <tr v-for="p in detailPayments" :key="p.id">
                <td class="mono">{{ p.outTradeNo || p.id }}</td>
                <td class="small dim">{{ p.source || '—' }}</td>
                <td><span class="status-tag" :class="p.status === 'paid' ? 'tag-success' : p.status === 'refunded' ? 'tag-warning' : 'tag-muted'">{{ p.status }}</span></td>
                <td class="amount text-right">¥ {{ fmtYuan2((Number(p.amountCents) || 0) * 100) }}</td>
                <td class="amount text-right">¥ {{ fmtYuan2((Number(p.refundedCents) || 0) * 100) }}</td>
              </tr>
              <tr v-if="!detailPayments.length"><td colspan="5" class="empty-cell">该用户暂无充值记录</td></tr>
            </tbody>
          </table>
        </div>
        <div class="modal-footer">
          <button class="btn btn-sm" @click="selected = null">关闭</button>
          <button class="btn btn-sm btn-primary" @click="gotoOrders">查看全部订单</button>
        </div>
      </div>
    </div>
  </section>
</template>

<style scoped>
.info-banner {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 12px 16px;
  margin-bottom: 16px;
  background: #eff6ff;
  border: 1px solid rgba(59, 130, 246, 0.18);
  border-radius: var(--radius-md);
  font-size: 12.5px;
  color: #1d4ed8;
  line-height: 1.75;
}
.info-banner svg { width: 16px; height: 16px; flex: none; margin-top: 3px; }
.info-banner strong { color: #1e40af; }
.info-banner code {
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  font-size: 11.5px;
  background: rgba(59, 130, 246, 0.1);
  padding: 1px 5px;
  border-radius: 4px;
}

.user-cell { display: flex; align-items: center; gap: 10px; }
.user-id { color: var(--color-text-primary); font-weight: 500; }
.avatar-sm {
  width: 30px;
  height: 30px;
  flex: none;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border-radius: 8px;
  font-size: 13px;
  font-weight: 700;
}
.avatar-sm.blue { background: var(--color-primary-light); color: var(--color-primary); }
.avatar-sm.green { background: var(--color-success-light); color: var(--color-success); }
.avatar-sm.purple { background: var(--color-info-light); color: var(--color-info); }
.avatar-sm.orange { background: var(--color-warning-light); color: var(--color-warning); }
.avatar-sm.pink { background: var(--color-pink-light); color: var(--color-pink); }
.danger-num { color: var(--color-danger); font-weight: 600; }
.unit { font-size: 11px; color: var(--color-text-placeholder); font-family: var(--font-family); }
.time-cell { font-size: 12px; color: var(--color-text-regular); font-variant-numeric: tabular-nums; }
.time-sub { font-size: 11px; color: var(--color-text-placeholder); margin-top: 2px; }

.user-modal { width: 880px; }
.modal-title { display: flex; align-items: center; gap: 10px; font-size: 15px; }
.modal-title .mono { font-size: 14px; }
.detail-stats { display: grid; grid-template-columns: repeat(5, 1fr); gap: 10px; margin-bottom: 20px; }
.detail-stat {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 12px 14px;
  background: #f8fafc;
  border: 1px solid var(--color-divider);
  border-radius: var(--radius-md);
}
.detail-stat span { font-size: 11px; color: var(--color-text-placeholder); }
.detail-stat b { font-size: 15px; color: var(--color-text-primary); font-weight: 600; }
.detail-stat i { font-size: 11px; font-style: normal; color: var(--color-text-placeholder); }

.meta-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 0 24px;
  padding: 4px 0 8px;
  border-top: 1px solid var(--color-divider);
  border-bottom: 1px solid var(--color-divider);
}
.meta-grid > div {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 12px;
  padding: 10px 0;
  font-size: 12.5px;
  border-bottom: 1px dashed var(--color-divider);
}
.meta-grid > div:last-child,
.meta-grid > div:nth-last-child(2) { border-bottom: none; }
.meta-grid span { color: var(--color-text-placeholder); flex: none; }
.meta-grid b { color: var(--color-text-regular); font-weight: 500; text-align: right; }
.meta-grid .span-2 { grid-column: span 2; }
.sub-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--color-text-primary);
  margin: 20px 0 10px;
}
.mini-table { width: 100%; border-collapse: collapse; font-size: 12px; }
.mini-table th {
  background: var(--color-table-head);
  color: var(--color-text-secondary);
  font-weight: 600;
  text-align: left;
  padding: 9px 10px;
  border-bottom: 1px solid var(--color-divider);
  white-space: nowrap;
}
.mini-table td { padding: 9px 10px; border-bottom: 1px solid var(--color-divider); }
.mini-table tbody tr:last-child td { border-bottom: none; }
.mini-table tbody tr:hover { background: var(--color-row-hover); }

/* 统计卡片：金额不拆行，长标签省略号兜底 */
.stat-card > div:last-child { min-width: 0; }
.stat-value { white-space: nowrap; }
.stat-card .stat-value.amount { font-size: 19px; letter-spacing: -0.4px; }
.stat-label { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
</style>
