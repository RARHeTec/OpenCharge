<script setup>
import { ref, computed, onMounted } from 'vue'

const props = defineProps({ apiBase: String })
const emit = defineEmits(['view-orders'])

const tenantId = ref('T1')
const profiles = ref([])
const orders = ref([])
const payments = ref([])
const error = ref('')
const profileError = ref('')
const loading = ref(false)
const keyword = ref('')
const statusFilter = ref('all')
const activityFilter = ref('all')
const sortBy = ref('recent')
const selected = ref(null)
const saving = ref(false)
const saveError = ref('')
const toast = ref('')

const OPERATOR_KEY = 'oc_admin_operator'
const operator = ref(localStorage.getItem(OPERATOR_KEY) || 'ops')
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

/* ---------- 数据加载：用户档案为主，订单/充值只做消费聚合 ---------- */
function req(path) {
  return fetch(`${props.apiBase}${path}`).then(async (res) => {
    const json = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(json.error || `HTTP ${res.status}`)
    return json
  })
}
async function load() {
  loading.value = true
  error.value = ''
  profileError.value = ''
  try {
    const q = `?tenantId=${encodeURIComponent(tenantId.value)}`
    const [u, o, p] = await Promise.all([
      req(`/api/admin/users${q}`).catch((e) => {
        // 档案接口不可用时降级为「仅订单聚合」，并明确告知，不伪造档案。
        profileError.value = e.message
        return { data: [] }
      }),
      req(`/api/admin/orders${q}`),
      req(`/api/admin/payments${q}`).catch(() => ({ data: [] })),
    ])
    profiles.value = u.data || []
    orders.value = o.data || []
    payments.value = p.data || []
  } catch (e) {
    error.value = `加载失败：${e.message}`
  } finally {
    loading.value = false
  }
}
onMounted(load)

/* ---------- 档案 + 订单 + 充值合并成一行用户 ---------- */
const users = computed(() => {
  const map = new Map()
  const ensure = (id) => {
    let u = map.get(id)
    if (!u) {
      u = {
        id, nickname: '', cardNo: '', status: 'enabled', statusReason: '', remark: '',
        balanceUnits: 0, cardStartEnabled: false, createdAt: '', updatedAt: '', updatedBy: '',
        hasProfile: false,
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
  for (const p of profiles.value) {
    const u = ensure(p.id)
    u.hasProfile = true
    u.nickname = p.nickname || ''
    u.cardNo = p.cardNo || ''
    u.status = p.status === 'disabled' ? 'disabled' : 'enabled'
    u.statusReason = p.statusReason || ''
    u.remark = p.remark || ''
    // balanceCents 单位是「分」，1 分 = 100 个 scale=4 单位
    u.balanceUnits = (Number(p.balanceCents) || 0) * 100
    u.cardStartEnabled = !!p.cardStartEnabled
    u.createdAt = p.createdAt || ''
    u.updatedAt = p.updatedAt || ''
    u.updatedBy = p.updatedBy || ''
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
    u.rechargeUnits += (Number(p.amountCents) || 0) * 100
    u.refundUnits += (Number(p.refundedCents) || 0) * 100
    u.payments.push(p)
  }
  return [...map.values()]
})

const WEEK = 7 * 24 * 3600 * 1000
/* 活跃度：与账号状态（启用/禁用）是两个维度，互不覆盖 */
function activityOf(u) {
  const last = u.lastAt ? new Date(u.lastAt).getTime() : 0
  const recent = last > 0 && Date.now() - last < WEEK
  if (u.exceptions > 0) return { key: 'attention', label: '需关注', cls: 'tag-warning' }
  if (recent) return { key: 'active', label: '活跃', cls: 'tag-success' }
  return { key: 'dormant', label: '沉默', cls: 'tag-muted' }
}
function accountOf(u) {
  return u.status === 'disabled'
    ? { key: 'disabled', label: '已禁用', cls: 'tag-danger' }
    : { key: 'enabled', label: '已启用', cls: 'tag-success' }
}

const summary = computed(() => {
  const list = users.value
  return {
    total: list.length,
    enabled: list.filter((u) => u.status !== 'disabled').length,
    disabled: list.filter((u) => u.status === 'disabled').length,
    active: list.filter((u) => activityOf(u).key === 'active').length,
    charge: list.reduce((n, u) => n + u.chargeUnits, 0),
    balance: list.reduce((n, u) => n + u.balanceUnits, 0),
    orders: list.reduce((n, u) => n + u.orderCount, 0),
  }
})

const filtered = computed(() => {
  const kw = keyword.value.trim().toLowerCase()
  let list = users.value.filter((u) => {
    if (statusFilter.value !== 'all' && accountOf(u).key !== statusFilter.value) return false
    if (activityFilter.value !== 'all' && activityOf(u).key !== activityFilter.value) return false
    if (!kw) return true
    if (u.id.toLowerCase().includes(kw)) return true
    if (u.nickname && u.nickname.toLowerCase().includes(kw)) return true
    if (u.cardNo && u.cardNo.toLowerCase().includes(kw)) return true
    return [...u.stations].some((s) => String(s).toLowerCase().includes(kw)) ||
      [...u.devices].some((d) => String(d).toLowerCase().includes(kw))
  })
  list = list.slice().sort((a, b) => {
    if (sortBy.value === 'spend') return b.chargeUnits - a.chargeUnits
    if (sortBy.value === 'orders') return b.orderCount - a.orderCount
    if (sortBy.value === 'balance') return b.balanceUnits - a.balanceUnits
    if (sortBy.value === 'recharge') return (b.rechargeUnits - b.refundUnits) - (a.rechargeUnits - a.refundUnits)
    return (b.lastAt || b.createdAt || '').localeCompare(a.lastAt || a.createdAt || '')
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
function initial(u) {
  const name = (u.nickname || '').trim()
  if (name) return name.charAt(0).toUpperCase()
  if (u.id === UNKNOWN) return '?'
  return (u.id.trim().charAt(0).toUpperCase() || '?')
}
function displayName(u) {
  return u.nickname || (u.id === UNKNOWN ? UNKNOWN : '未设置昵称')
}
const detailOrders = computed(() => selected.value
  ? selected.value.orders.slice().sort((a, b) => (b.createdAt || '').localeCompare(a.createdAt || '')).slice(0, 10)
  : [])
const detailPayments = computed(() => selected.value ? selected.value.payments.slice() : [])

/* ---------- 编辑 / 禁用 / 充值 ---------- */
const edit = ref(null)        // 编辑弹窗的表单副本
const toggle = ref(null)      // 禁用/启用确认
const recharge = ref(null)    // 充值弹窗
const RECHARGE_PRESETS = [20, 50, 100, 200, 500]

function openEdit(u) {
  if (!u.hasProfile) return
  saveError.value = ''
  edit.value = {
    user: u,
    nickname: u.nickname,
    remark: u.remark,
    cardStartEnabled: u.cardStartEnabled,
    status: u.status,
    statusReason: u.statusReason,
  }
}
function openToggle(u) {
  if (!u.hasProfile) return
  saveError.value = ''
  toggle.value = {
    user: u,
    next: u.status === 'disabled' ? 'enabled' : 'disabled',
    reason: '',
  }
}
function flash(msg) {
  toast.value = msg
  setTimeout(() => { if (toast.value === msg) toast.value = '' }, 3200)
}

/* ---------- 充值 ---------- */
function openRecharge(u) {
  if (!u.hasProfile) return
  saveError.value = ''
  recharge.value = {
    user: u,
    amount: '50',
    reason: '',
    // 一次操作一个 requestId：重复提交（连点、网络重试）只入账一次。
    requestId: newRequestId(),
  }
}
// 前端只做格式校验，金额一律以字符串提交给后端解析，不做浮点运算。
function validAmount(s) {
  const v = String(s || '').trim()
  if (!/^\d{1,6}(\.\d{1,2})?$/.test(v)) return false
  const cents = Math.round(Number(v) * 100)
  return cents >= 1 && cents <= 1000000
}
const rechargeCents = computed(() => {
  const r = recharge.value
  if (!r || !validAmount(r.amount)) return 0
  return Math.round(Number(String(r.amount).trim()) * 100)
})
const balanceAfterCents = computed(() => {
  const r = recharge.value
  if (!r) return 0
  return (Number(r.user.balanceUnits) || 0) / 100 + rechargeCents.value
})
function newRequestId() {
  const c = globalThis.crypto
  if (c && typeof c.randomUUID === 'function') return c.randomUUID()
  return `req-${Date.now()}-${Math.random().toString(16).slice(2, 10)}`
}
function pickPreset(v) {
  if (recharge.value) recharge.value.amount = String(v)
}
async function submitRecharge() {
  const r = recharge.value
  if (!r) return
  saveError.value = ''
  const op = operator.value.trim()
  if (!op) { saveError.value = '请填写操作人'; return }
  if (!validAmount(r.amount)) {
    saveError.value = '请输入 0.01 至 10000.00 之间的金额，最多两位小数'
    return
  }
  if (!r.reason.trim()) { saveError.value = '请填写充值原因'; return }
  saving.value = true
  try {
    persistOperator()
    const res = await fetch(
      `${props.apiBase}/api/admin/users/${encodeURIComponent(r.user.id)}/recharge?tenantId=${encodeURIComponent(tenantId.value)}`,
      {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          amount: String(r.amount).trim(),
          reason: r.reason.trim(),
          operator: op,
          requestId: r.requestId,
        }),
      })
    const json = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(json.error || `HTTP ${res.status}`)
    const after = json.balanceCents ?? balanceAfterCents.value
    const amount = json.amountCents ?? rechargeCents.value
    // 用后端返回的权威余额覆盖本地值，避免前后端各算一遍。
    r.user.balanceUnits = (Number(after) || 0) * 100
    recharge.value = null
    flash(`已充值 ¥${(amount / 100).toFixed(2)}，当前余额 ¥${(after / 100).toFixed(2)}`)
    await load()
  } catch (e) {
    saveError.value = `充值失败：${e.message}`
  } finally {
    saving.value = false
  }
}
async function patchUser(id, body) {
  const res = await fetch(
    `${props.apiBase}/api/admin/users/${encodeURIComponent(id)}?tenantId=${encodeURIComponent(tenantId.value)}`,
    { method: 'PATCH', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) })
  const json = await res.json().catch(() => ({}))
  if (!res.ok) throw new Error(json.error || `HTTP ${res.status}`)
  return json
}
function persistOperator() {
  localStorage.setItem(OPERATOR_KEY, operator.value.trim() || 'ops')
}

async function saveEdit() {
  const f = edit.value
  if (!f) return
  saveError.value = ''
  const op = operator.value.trim()
  if (!op) { saveError.value = '请填写操作人'; return }
  if (f.status === 'disabled' && !f.statusReason.trim()) {
    saveError.value = '禁用时必须填写原因，便于后续审计'
    return
  }
  // 只提交真正变化的字段：改备注绝不会顺带改动账号状态。
  const body = { operator: op }
  if (f.nickname.trim() !== f.user.nickname) body.nickname = f.nickname.trim()
  if (f.remark.trim() !== f.user.remark) body.remark = f.remark.trim()
  if (f.cardStartEnabled !== f.user.cardStartEnabled) body.cardStartEnabled = f.cardStartEnabled
  if (f.status !== f.user.status) {
    body.status = f.status
    body.statusReason = f.status === 'disabled' ? f.statusReason.trim() : ''
  } else if (f.status === 'disabled' && f.statusReason.trim() !== f.user.statusReason) {
    body.statusReason = f.statusReason.trim()
  }
  if (Object.keys(body).length === 1) {
    edit.value = null
    return
  }
  saving.value = true
  try {
    persistOperator()
    await patchUser(f.user.id, body)
    const statusChanged = body.status && body.status !== f.user.status
    edit.value = null
    flash(statusChanged
      ? (body.status === 'disabled' ? '账号已禁用，C 端将立即无法发起充电' : '账号已恢复启用')
      : '用户资料已更新')
    await load()
  } catch (e) {
    saveError.value = `保存失败：${e.message}`
  } finally {
    saving.value = false
  }
}

async function confirmToggle() {
  const t = toggle.value
  if (!t) return
  saveError.value = ''
  const op = operator.value.trim()
  if (!op) { saveError.value = '请填写操作人'; return }
  if (t.next === 'disabled' && !t.reason.trim()) {
    saveError.value = '请填写禁用原因'
    return
  }
  saving.value = true
  try {
    persistOperator()
    await patchUser(t.user.id, {
      operator: op,
      status: t.next,
      statusReason: t.next === 'disabled' ? t.reason.trim() : '',
    })
    toggle.value = null
    flash(t.next === 'disabled' ? '账号已禁用，C 端将立即无法发起充电' : '账号已恢复启用')
    await load()
  } catch (e) {
    saveError.value = `操作失败：${e.message}`
  } finally {
    saving.value = false
  }
}

function exportCsv() {
  const head = ['用户ID', '昵称', '卡号', '账号状态', '禁用原因', '备注', '钱包余额(元)', '订单数', '已完成', '异常单',
    '累计电量(kWh)', '累计实收(元)', '充值净额(元)', '首次出现', '最近活跃', '关联场站']
  const lines = filtered.value.map((u) => [
    u.id, u.nickname, u.cardNo, accountOf(u).label, u.statusReason, u.remark,
    fmtMoney4(u.balanceUnits), u.orderCount, u.completed, u.exceptions,
    fmtEnergy(u.energyUnits), fmtMoney4(u.chargeUnits), fmtMoney4(u.rechargeUnits - u.refundUnits),
    fmtTime(u.firstAt || u.createdAt), fmtTime(u.lastAt), [...u.stations].join(' '),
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
        <p class="page-desc">微信授权用户档案 + 充电消费聚合；禁用后 C 端立即无法发起充电与充值</p>
      </div>
      <div class="page-actions">
        <button class="btn btn-sm" :disabled="!filtered.length" @click="exportCsv">导出 CSV</button>
        <button class="btn btn-sm btn-primary" :disabled="loading" @click="load">{{ loading ? '加载中…' : '刷新数据' }}</button>
      </div>
    </div>

    <div class="info-banner">
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z" /><path d="M12 8v4m0 4h.01" /></svg>
      <div>
        <strong>数据口径</strong>：档案、账号状态与钱包余额来自 <code>GET /api/admin/users</code>；订单数、电量与实收按 <code>userId</code> 从订单/充值记录聚合，受这两个接口的分页上限约束（订单默认最近 50 条）。
        禁用为服务端强制校验：即便用户手里还有未过期的会话，启动充电、充值、修改设置都会被拒绝（<code>403 user_disabled</code>）。
      </div>
    </div>

    <div class="stat-grid">
      <div class="stat-card">
        <div class="stat-icon blue"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M17 21v-2a4 4 0 00-4-4H5a4 4 0 00-4 4v2M9 11a4 4 0 100-8 4 4 0 000 8zM23 21v-2a4 4 0 00-3-3.87M16 3.13a4 4 0 010 7.75" /></svg></div>
        <div><div class="stat-value">{{ summary.total }}</div><div class="stat-label">用户总数</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon green"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M22 11.08V12a10 10 0 11-5.93-9.14M22 4L12 14.01l-3-3" /></svg></div>
        <div><div class="stat-value">{{ summary.enabled }}</div><div class="stat-label">已启用</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon red"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M18.36 6.64a9 9 0 11-12.73 0M12 2v10" /></svg></div>
        <div><div class="stat-value">{{ summary.disabled }}</div><div class="stat-label">已禁用</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon purple"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M22 12h-4l-3 9L9 3l-3 9H2" /></svg></div>
        <div><div class="stat-value">{{ summary.active }}</div><div class="stat-label">活跃用户（7天）</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon orange"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 1v22M17 5H9.5a3.5 3.5 0 000 7h5a3.5 3.5 0 010 7H6" /></svg></div>
        <div><div class="stat-value amount">¥ {{ fmtYuan2(summary.charge) }}</div><div class="stat-label">累计实收</div></div>
      </div>
    </div>

    <p v-if="error" class="error">{{ error }}</p>
    <p v-else-if="profileError" class="error">用户档案接口不可用（{{ profileError }}），当前仅显示订单聚合视图，无法编辑或禁用。</p>
    <p v-if="toast" class="notice">{{ toast }}</p>

    <div class="filter-bar">
      <div class="filter-item">
        <label class="filter-label">租户 ID</label>
        <input v-model="tenantId" class="input input-narrow" @change="load" />
      </div>
      <div class="filter-item">
        <label class="filter-label">关键词</label>
        <input v-model="keyword" class="input input-wide" placeholder="用户 ID / 昵称 / 卡号 / 场站" />
      </div>
      <div class="filter-item">
        <label class="filter-label">账号状态</label>
        <select v-model="statusFilter" class="select">
          <option value="all">全部</option>
          <option value="enabled">已启用</option>
          <option value="disabled">已禁用</option>
        </select>
      </div>
      <div class="filter-item">
        <label class="filter-label">活跃度</label>
        <select v-model="activityFilter" class="select">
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
          <option value="balance">钱包余额</option>
        </select>
      </div>
      <div class="filter-spacer"></div>
      <span class="filter-meta">共 {{ filtered.length }} / {{ users.length }} 位用户 · 余额合计 ¥ {{ fmtYuan2(summary.balance) }}</span>
    </div>

    <div class="card">
      <div class="card-head">
        <span class="card-title">用户列表</span>
        <span class="card-subtitle">点击「详情」查看订单与充值明细；「编辑」可改昵称/备注/卡启动开关，也可禁用账号</span>
      </div>
      <div class="table-wrap">
        <table class="data-table">
          <thead>
            <tr>
              <th style="min-width: 210px;">用户</th>
              <th style="min-width: 150px;">卡号</th>
              <th>账号状态</th>
              <th class="text-right">钱包余额</th>
              <th class="text-right">订单 / 异常</th>
              <th class="text-right">累计实收</th>
              <th>最近活跃</th>
              <th class="text-right" style="min-width: 200px;">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="u in filtered" :key="u.id" :class="{ 'row-disabled': u.status === 'disabled' }">
              <td>
                <div class="user-cell">
                  <span class="avatar-sm" :class="avatarColor(u.id)">{{ initial(u) }}</span>
                  <div class="user-text">
                    <div class="user-name">
                      {{ displayName(u) }}
                      <span v-if="!u.hasProfile" class="status-tag tag-muted">无档案</span>
                    </div>
                    <div class="mono user-id" :title="u.id">{{ u.id }}</div>
                  </div>
                </div>
              </td>
              <td class="mono dim">{{ u.cardNo || '—' }}</td>
              <td>
                <span class="status-tag" :class="accountOf(u).cls" :title="u.statusReason || ''">{{ accountOf(u).label }}</span>
                <span class="status-tag" :class="activityOf(u).cls" style="margin-left: 6px;">{{ activityOf(u).label }}</span>
              </td>
              <td class="amount text-right">¥ {{ fmtYuan2(u.balanceUnits) }}</td>
              <td class="text-right">
                <span class="amount">{{ u.orderCount }}</span>
                <span v-if="u.exceptions" class="danger-num"> / {{ u.exceptions }}</span>
                <span v-else class="dim"> / 0</span>
              </td>
              <td class="amount text-right">¥ {{ fmtYuan2(u.chargeUnits) }}</td>
              <td>
                <div class="time-cell">{{ u.lastAt ? fmtTime(u.lastAt) : '—' }}</div>
                <div class="time-sub">{{ u.lastAt ? timeAgo(u.lastAt) : (u.createdAt ? `注册于 ${fmtTime(u.createdAt)}` : '无记录') }}</div>
              </td>
              <td class="text-right">
                <button class="btn btn-sm btn-text" @click="selected = u">详情</button>
                <button class="btn btn-sm btn-text" :disabled="!u.hasProfile" :title="u.hasProfile ? '' : '缺少用户档案，无法充值'" @click="openRecharge(u)">充值</button>
                <button class="btn btn-sm btn-text" :disabled="!u.hasProfile" :title="u.hasProfile ? '' : '缺少用户档案，无法编辑'" @click="openEdit(u)">编辑</button>
                <button
                  class="btn btn-sm btn-text"
                  :class="u.status === 'disabled' ? 'text-success' : 'text-danger'"
                  :disabled="!u.hasProfile"
                  @click="openToggle(u)"
                >{{ u.status === 'disabled' ? '启用' : '禁用' }}</button>
              </td>
            </tr>
            <tr v-if="!filtered.length"><td colspan="8" class="empty-cell">{{ error ? '数据加载失败' : '没有符合条件的用户' }}</td></tr>
          </tbody>
        </table>
      </div>
    </div>

    <!-- 用户详情弹窗 -->
    <div v-if="selected" class="modal-mask" @click.self="selected = null">
      <div class="modal user-modal">
        <div class="modal-head">
          <div class="modal-title">
            <span class="avatar-sm" :class="avatarColor(selected.id)">{{ initial(selected) }}</span>
            <span class="user-name-lg">{{ displayName(selected) }}</span>
            <span class="status-tag" :class="accountOf(selected).cls">{{ accountOf(selected).label }}</span>
            <span class="status-tag" :class="activityOf(selected).cls">{{ activityOf(selected).label }}</span>
          </div>
          <button class="modal-close" @click="selected = null">×</button>
        </div>
        <div class="modal-body">
          <div class="detail-stats">
            <div class="detail-stat"><span>钱包余额</span><b class="amount">¥ {{ fmtMoney4(selected.balanceUnits) }}</b></div>
            <div class="detail-stat"><span>订单数</span><b class="amount">{{ selected.orderCount }}</b></div>
            <div class="detail-stat"><span>已完成 / 异常</span><b class="amount">{{ selected.completed }} / {{ selected.exceptions }}</b></div>
            <div class="detail-stat"><span>累计电量</span><b class="amount">{{ fmtEnergy(selected.energyUnits) }} <i>kWh</i></b></div>
            <div class="detail-stat"><span>累计实收</span><b class="amount">¥ {{ fmtMoney4(selected.chargeUnits) }}</b></div>
          </div>

          <div class="meta-grid">
            <div><span>用户 ID（openid）</span><b class="mono">{{ selected.id }}</b></div>
            <div><span>卡号</span><b class="mono">{{ selected.cardNo || '—' }}</b></div>
            <div><span>昵称</span><b>{{ selected.nickname || '—' }}</b></div>
            <div><span>卡启动开关</span><b>{{ selected.cardStartEnabled ? '已开启' : '已关闭' }}</b></div>
            <div><span>注册时间</span><b>{{ fmtTime(selected.createdAt) }}</b></div>
            <div><span>最近活跃</span><b>{{ selected.lastAt ? `${fmtTime(selected.lastAt)}（${timeAgo(selected.lastAt)}）` : '—' }}</b></div>
            <div><span>禁用原因</span><b>{{ selected.statusReason || '—' }}</b></div>
            <div><span>备注</span><b>{{ selected.remark || '—' }}</b></div>
            <div><span>最近操作</span><b>{{ fmtTime(selected.updatedAt) }}<template v-if="selected.updatedBy"> · {{ selected.updatedBy }}</template></b></div>
            <div><span>充值净额</span><b class="amount">¥ {{ fmtMoney4(selected.rechargeUnits - selected.refundUnits) }}</b></div>
            <div><span>离线补单</span><b>{{ selected.offline }} 单</b></div>
            <div><span>平台计费金额</span><b class="amount">¥ {{ fmtMoney4(selected.platformUnits) }}</b></div>
            <div class="span-2"><span>关联场站 / 设备</span><b>{{ setJoin(selected.stations) }} / {{ setJoin(selected.devices) }}</b></div>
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
          <button v-if="selected.hasProfile" class="btn btn-sm" @click="openRecharge(selected); selected = null">充值</button>
          <button v-if="selected.hasProfile" class="btn btn-sm" @click="openEdit(selected); selected = null">编辑资料</button>
          <button class="btn btn-sm btn-primary" @click="gotoOrders">查看全部订单</button>
        </div>
      </div>
    </div>

    <!-- 编辑资料 -->
    <div v-if="edit" class="modal-mask" @click.self="edit = null">
      <div class="modal edit-modal">
        <div class="modal-head">
          <div class="modal-title">编辑用户 · <span class="mono">{{ edit.user.id }}</span></div>
          <button class="modal-close" @click="edit = null">×</button>
        </div>
        <div class="modal-body">
          <div class="form-row">
            <label class="form-label">昵称</label>
            <input v-model="edit.nickname" class="input" maxlength="32" placeholder="最多 32 个字符" />
          </div>
          <div class="form-row">
            <label class="form-label">备注</label>
            <textarea v-model="edit.remark" class="input textarea" rows="2" maxlength="200" placeholder="运营备注，仅后台可见"></textarea>
          </div>
          <div class="form-row form-inline">
            <label class="form-label">卡启动</label>
            <label class="switch-line">
              <input type="checkbox" v-model="edit.cardStartEnabled" />
              <span>允许该用户刷卡直接启动（关闭后只能扫码启动）</span>
            </label>
          </div>
          <div class="form-row">
            <label class="form-label">账号状态</label>
            <div class="radio-line">
              <label><input type="radio" value="enabled" v-model="edit.status" /> 启用</label>
              <label><input type="radio" value="disabled" v-model="edit.status" /> 禁用</label>
            </div>
          </div>
          <div v-if="edit.status === 'disabled'" class="form-row">
            <label class="form-label">禁用原因 <em>*</em></label>
            <textarea v-model="edit.statusReason" class="input textarea" rows="2" maxlength="200" placeholder="例如：风控冻结 / 恶意占位 / 欠费未结"></textarea>
          </div>
          <div class="form-row">
            <label class="form-label">操作人</label>
            <input v-model="operator" class="input input-narrow" maxlength="32" placeholder="ops" />
          </div>
          <p v-if="saveError" class="error">{{ saveError }}</p>
        </div>
        <div class="modal-footer">
          <button class="btn btn-sm" :disabled="saving" @click="edit = null">取消</button>
          <button class="btn btn-sm btn-primary" :disabled="saving" @click="saveEdit">{{ saving ? '保存中…' : '保存' }}</button>
        </div>
      </div>
    </div>

    <!-- 充值 -->
    <div v-if="recharge" class="modal-mask" @click.self="recharge = null">
      <div class="modal recharge-modal">
        <div class="modal-head">
          <div class="modal-title">余额充值 · <span class="mono">{{ recharge.user.id }}</span></div>
          <button class="modal-close" @click="recharge = null">×</button>
        </div>
        <div class="modal-body">
          <div class="recharge-user">
            <div>
              <span class="user-name-lg">{{ displayName(recharge.user) }}</span>
              <span class="mono dim">{{ recharge.user.cardNo || '无卡号' }}</span>
            </div>
            <div class="recharge-balance">
              <span>当前余额</span>
              <b class="amount">¥ {{ fmtYuan2(recharge.user.balanceUnits) }}</b>
            </div>
          </div>

          <div v-if="recharge.user.status === 'disabled'" class="recharge-warn">
            该账号处于禁用状态：充值会正常入账，但用户需解禁后才能使用余额充电。
          </div>

          <div class="form-row">
            <label class="form-label">充值金额 <em>*</em></label>
            <div class="preset-row">
              <button
                v-for="p in RECHARGE_PRESETS"
                :key="p"
                class="preset-chip"
                :class="{ active: String(recharge.amount) === String(p) }"
                @click="pickPreset(p)"
              >¥{{ p }}</button>
            </div>
            <div class="amount-input">
              <span class="currency">¥</span>
              <input
                v-model="recharge.amount"
                class="input"
                inputmode="decimal"
                maxlength="9"
                placeholder="0.01 - 10000.00"
                @input="saveError = ''"
              />
            </div>
            <p class="form-hint">
              <span>最多两位小数；提交后立即计入钱包余额，并下发到正在充电的枪。</span>
              <span v-if="rechargeCents > 0" class="hint-after">
                充值后余额 <b class="amount">¥ {{ (balanceAfterCents / 100).toFixed(2) }}</b>
              </span>
            </p>
          </div>
          <div class="form-row">
            <label class="form-label">充值原因 <em>*</em></label>
            <textarea
              v-model="recharge.reason"
              class="input textarea"
              rows="2"
              maxlength="200"
              placeholder="例如：投诉补偿 / 现场促销返还 / 结清多扣金额"
              @input="saveError = ''"
            ></textarea>
          </div>
          <div class="form-row">
            <label class="form-label">操作人</label>
            <input v-model="operator" class="input input-narrow" maxlength="32" placeholder="ops" @input="saveError = ''" />
          </div>
          <p v-if="saveError" class="error">{{ saveError }}</p>
        </div>
        <div class="modal-footer">
          <button class="btn btn-sm" :disabled="saving" @click="recharge = null">取消</button>
          <button class="btn btn-sm btn-primary" :disabled="saving" @click="submitRecharge">
            {{ saving ? '提交中…' : `确认充值${rechargeCents > 0 ? ` ¥${(rechargeCents / 100).toFixed(2)}` : ''}` }}
          </button>
        </div>
      </div>
    </div>

    <!-- 禁用 / 启用确认 -->
    <div v-if="toggle" class="modal-mask" @click.self="toggle = null">
      <div class="modal confirm-modal">
        <div class="modal-head">
          <div class="modal-title">{{ toggle.next === 'disabled' ? '禁用账号' : '恢复启用' }}</div>
          <button class="modal-close" @click="toggle = null">×</button>
        </div>
        <div class="modal-body">
          <div class="confirm-user">
            <span class="user-name-lg">{{ displayName(toggle.user) }}</span>
            <span class="mono dim">{{ toggle.user.id }}</span>
          </div>
          <p class="confirm-text">
            <template v-if="toggle.next === 'disabled'">
              禁用后该用户的 <b>启动充电、充值、修改设置会被立即拒绝</b>，已产生的订单与钱包余额不受影响。
            </template>
            <template v-else>恢复启用后，该用户可继续扫码充电与充值。</template>
          </p>
          <div v-if="toggle.next === 'disabled'" class="form-row">
            <label class="form-label">禁用原因 <em>*</em></label>
            <textarea v-model="toggle.reason" class="input textarea" rows="2" maxlength="200" placeholder="记录原因，便于后续审计与复启"></textarea>
          </div>
          <div class="form-row">
            <label class="form-label">操作人</label>
            <input v-model="operator" class="input input-narrow" maxlength="32" placeholder="ops" />
          </div>
          <p v-if="saveError" class="error">{{ saveError }}</p>
        </div>
        <div class="modal-footer">
          <button class="btn btn-sm" :disabled="saving" @click="toggle = null">取消</button>
          <button
            class="btn btn-sm"
            :class="toggle.next === 'disabled' ? 'btn-danger' : 'btn-success'"
            :disabled="saving"
            @click="confirmToggle"
          >{{ saving ? '处理中…' : (toggle.next === 'disabled' ? '确认禁用' : '确认启用') }}</button>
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
.user-text { min-width: 0; }
.user-name {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  font-weight: 600;
  color: var(--color-text-primary);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.user-id {
  color: var(--color-text-placeholder);
  font-size: 11.5px;
  margin-top: 2px;
  max-width: 190px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.user-name-lg { font-size: 15px; font-weight: 600; color: var(--color-text-primary); }
.avatar-sm {
  width: 32px;
  height: 32px;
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
.row-disabled { background: #fff8f8; }
.row-disabled:hover { background: #fff1f1 !important; }
.text-success { color: var(--color-success); }
.text-success:hover { color: var(--color-success-hover); }
.text-danger { color: var(--color-danger); }
.text-danger:hover { color: var(--color-danger-hover); }

.user-modal { width: 880px; }
.edit-modal { width: 520px; }
.confirm-modal { width: 480px; }
.recharge-modal { width: 520px; }

/* 充值弹窗 */
.recharge-user {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding: 12px 14px;
  margin-bottom: 16px;
  background: #f8fafc;
  border: 1px solid var(--color-divider);
  border-radius: var(--radius-md);
}
.recharge-user > div:first-child { display: flex; flex-direction: column; gap: 3px; min-width: 0; }
.recharge-user .mono { font-size: 11.5px; }
.recharge-balance { display: flex; flex-direction: column; align-items: flex-end; gap: 4px; flex: none; }
.recharge-balance span { font-size: 11px; color: var(--color-text-placeholder); }
.recharge-balance b { font-size: 17px; color: var(--color-text-primary); }
.recharge-warn {
  padding: 9px 12px;
  margin-bottom: 16px;
  font-size: 12px;
  line-height: 1.7;
  color: #92400e;
  background: var(--color-warning-light, #fffbeb);
  border: 1px solid rgba(245, 158, 11, 0.28);
  border-radius: var(--radius-md);
}
.preset-row { display: flex; gap: 8px; flex-wrap: wrap; }
.preset-chip {
  flex: 1;
  min-width: 64px;
  height: 32px;
  font-size: 12.5px;
  font-weight: 600;
  color: var(--color-text-regular);
  background: #fff;
  border: 1px solid var(--color-divider);
  border-radius: var(--radius-md);
  cursor: pointer;
  transition: all 0.15s;
}
.preset-chip:hover { border-color: var(--color-primary); color: var(--color-primary); }
.preset-chip.active {
  color: var(--color-primary);
  background: var(--color-primary-light);
  border-color: var(--color-primary);
}
.amount-input { display: flex; align-items: center; gap: 8px; }
.amount-input .input { flex: 1; font-size: 15px; font-variant-numeric: tabular-nums; }
.currency { font-size: 15px; color: var(--color-text-placeholder); flex: none; }
.form-hint {
  margin: 0;
  font-size: 11.5px;
  line-height: 1.7;
  color: var(--color-text-placeholder);
}
.form-hint b { color: var(--color-text-regular); font-variant-numeric: tabular-nums; white-space: nowrap; }
.hint-after { display: block; margin-top: 2px; color: var(--color-text-secondary); }
.hint-after b { font-size: 12.5px; }
.modal-title { display: flex; align-items: center; gap: 10px; font-size: 15px; }
.modal-title .mono { font-size: 13px; }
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
.meta-grid b {
  color: var(--color-text-regular);
  font-weight: 500;
  text-align: right;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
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

/* 表单 */
.form-row { display: flex; flex-direction: column; gap: 8px; margin-bottom: 16px; }
.form-row.form-inline { gap: 6px; }
.form-label { font-size: 12.5px; color: var(--color-text-secondary); font-weight: 500; }
.form-label em { color: var(--color-danger); font-style: normal; margin-left: 2px; }
.textarea { height: auto; padding: 8px 12px; line-height: 1.6; resize: vertical; font-family: inherit; }
.switch-line { display: flex; align-items: center; gap: 8px; font-size: 12.5px; color: var(--color-text-regular); }
.switch-line input { width: 16px; height: 16px; accent-color: var(--color-primary); }
.radio-line { display: flex; gap: 20px; font-size: 13px; color: var(--color-text-regular); }
.radio-line label { display: flex; align-items: center; gap: 6px; cursor: pointer; }
.radio-line input { accent-color: var(--color-primary); }
.confirm-text { font-size: 13px; line-height: 1.8; color: var(--color-text-regular); margin: 0 0 16px; }
.confirm-text b { color: var(--color-text-primary); }
.confirm-user {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 12px 14px;
  margin-bottom: 14px;
  background: #f8fafc;
  border: 1px solid var(--color-divider);
  border-radius: var(--radius-md);
}
.confirm-user .mono { word-break: break-all; }

/* 统计卡片：金额不拆行，长标签省略号兜底 */
.stat-card > div:last-child { min-width: 0; }
.stat-value { white-space: nowrap; }
.stat-card .stat-value.amount { font-size: 19px; letter-spacing: -0.4px; }
.stat-label { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
</style>
