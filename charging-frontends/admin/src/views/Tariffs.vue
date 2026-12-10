<script setup>
import { ref, computed, onMounted } from 'vue'

const props = defineProps({ apiBase: String })
const tenantId = ref('T1')
const stationId = ref('S1')

const versions = ref([])
const error = ref('')
const notice = ref('')
const saving = ref(false)

// 48 half-hour slots, each with a 5-decimal price string.
const prices = ref(Array.from({ length: 48 }, () => '0.60000'))
const effective = ref(defaultEffective())

function defaultEffective() {
  const d = new Date()
  d.setSeconds(0, 0)
  const pad = (n) => String(n).padStart(2, '0')
  const off = -d.getTimezoneOffset()
  const sign = off >= 0 ? '+' : '-'
  const hh = pad(Math.floor(Math.abs(off) / 60))
  const mm = pad(Math.abs(off) % 60)
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}:00${sign}${hh}:${mm}`
}

function slotTime(slot) {
  const h = Math.floor(slot / 2)
  const m = slot % 2 === 0 ? '00' : '30'
  return `${String(h).padStart(2, '0')}:${m}`
}

// Period presets: 尖峰平谷 ranges (configurable per tenant in a real system).
const presets = [
  { name: '谷', from: 0, to: 15, price: '0.30000' },
  { name: '平', from: 16, to: 23, price: '0.60000' },
  { name: '峰', from: 24, to: 39, price: '0.90000' },
  { name: '尖', from: 40, to: 47, price: '1.20000' },
]

function applyPresets() {
  const next = [...prices.value]
  for (const p of presets) {
    for (let i = p.from; i <= p.to && i < 48; i++) next[i] = p.price
  }
  prices.value = next
}

const priceRe = /^\d+(\.\d{1,5})?$/
const invalidSlots = computed(() => {
  const bad = []
  prices.value.forEach((v, i) => {
    if (!priceRe.test(v.trim())) bad.push(i)
  })
  return bad
})

const canSave = computed(() => invalidSlots.value.length === 0 && tenantId.value && stationId.value)

async function loadVersions() {
  if (!tenantId.value) return
  try {
    const url = `${props.apiBase}/api/admin/tariffs?tenantId=${encodeURIComponent(tenantId.value)}&stationId=${encodeURIComponent(stationId.value)}`
    const res = await fetch(url)
    if (!res.ok) throw new Error(`HTTP ${res.status}`)
    const json = await res.json()
    versions.value = json.data || []
    error.value = ''
  } catch (e) {
    error.value = `加载失败：${e.message}`
  }
}

async function save() {
  if (!canSave.value) return
  saving.value = true
  notice.value = ''
  try {
    const slots = prices.value.map((p, i) => ({ slot: i, price: p.trim() }))
    const res = await fetch(`${props.apiBase}/api/admin/tariffs`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        tenantId: tenantId.value,
        stationId: stationId.value,
        effective: effective.value,
        slots,
      }),
    })
    const json = await res.json()
    if (!res.ok) throw new Error(json.error || `HTTP ${res.status}`)
    notice.value = `已发布版本 ${json.id}，生效时间 ${json.effective}`
    await loadVersions()
  } catch (e) {
    error.value = `发布失败：${e.message}`
  } finally {
    saving.value = false
  }
}

function loadIntoEditor(v) {
  if (!v.slots) return
  const next = Array.from({ length: 48 }, () => '0.00000')
  for (const s of v.slots) next[s.slot] = s.price
  prices.value = next
  effective.value = v.effective
  notice.value = `已载入版本 ${v.id} 的价格，修改后发布将生成新版本`
}

onMounted(loadVersions)
</script>

<template>
  <section>
    <div class="page-header">
      <div>
        <h2 class="page-title">电价版本管理</h2>
        <p class="page-desc">电价版本是不可变快照：修改后发布生成新版本，历史订单仍按原版本计价</p>
      </div>
      <div class="page-actions">
        <button class="btn btn-sm" @click="loadVersions">刷新版本</button>
      </div>
    </div>

    <p v-if="error" class="error">{{ error }}</p>
    <p v-if="notice" class="notice">{{ notice }}</p>

    <div class="filter-bar">
      <div class="filter-item">
        <label class="filter-label">租户 ID</label>
        <input v-model="tenantId" class="input input-narrow" @change="loadVersions" />
      </div>
      <div class="filter-item">
        <label class="filter-label">场站 ID</label>
        <input v-model="stationId" class="input input-narrow" @change="loadVersions" />
      </div>
      <div class="filter-item">
        <label class="filter-label">生效时间</label>
        <input v-model="effective" class="input input-wide input-mono" />
      </div>
      <div class="filter-spacer"></div>
      <span class="filter-meta">{{ versions.length }} 个历史版本</span>
    </div>

    <div class="card">
      <div class="card-head">
        <span class="card-title">48 时段价格编辑</span>
        <div class="presets">
          <button v-for="p in presets" :key="p.name" class="btn btn-sm btn-text"
                  @click="prices = prices.map((v, i) => (i >= p.from && i <= p.to ? p.price : v))">
            {{ p.name }} {{ p.price }}
          </button>
          <button class="btn btn-sm btn-text" @click="applyPresets">应用尖峰平谷</button>
        </div>
      </div>

      <div class="grid">
        <div v-for="(price, i) in prices" :key="i" class="cell" :class="{ bad: invalidSlots.includes(i) }">
          <span class="time">{{ slotTime(i) }}</span>
          <input v-model="prices[i]" class="price" placeholder="0.60000" />
        </div>
      </div>

      <div class="footer">
        <span v-if="invalidSlots.length" class="error" style="margin: 0;">
          {{ invalidSlots.length }} 个时段价格格式不合法（需 0 或最多 5 位小数）
        </span>
        <span v-else class="card-subtitle">单位：元/kWh · 最多 5 位小数</span>
        <div class="filter-spacer"></div>
        <button :disabled="!canSave || saving" class="btn btn-primary" @click="save">
          {{ saving ? '发布中…' : '发布新版本' }}
        </button>
      </div>
    </div>

    <div class="card">
      <div class="card-head">
        <span class="card-title">历史版本</span>
        <span class="card-subtitle">共 {{ versions.length }} 个版本</span>
      </div>
      <div class="table-wrap">
        <table class="data-table">
          <thead><tr><th>版本 ID</th><th>生效时间</th><th class="text-right">时段数</th><th style="width: 120px;">操作</th></tr></thead>
          <tbody>
            <tr v-for="v in versions" :key="v.id">
              <td class="mono">{{ v.id }}</td>
              <td class="mono">{{ v.effective }}</td>
              <td class="text-right">{{ v.slots?.length ?? 0 }}</td>
              <td><button class="btn btn-sm btn-text" @click="loadIntoEditor(v)">载入编辑</button></td>
            </tr>
            <tr v-if="!versions.length"><td colspan="4" class="empty-cell">暂无版本</td></tr>
          </tbody>
        </table>
      </div>
    </div>
  </section>
</template>

<style scoped>
.card + .card { margin-top: 16px; }
.presets { display: flex; gap: 2px; flex-wrap: wrap; }
.grid { display: grid; grid-template-columns: repeat(6, 1fr); gap: 8px; }
.cell {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px;
  border: 1px solid var(--color-divider);
  border-radius: var(--radius-sm);
  transition: border-color 0.2s ease;
}
.cell:focus-within { border-color: var(--color-primary); box-shadow: 0 0 0 2px var(--color-primary-light); }
.cell.bad { border-color: var(--color-danger); background: var(--color-danger-light); }
.time { font-size: 12px; color: var(--color-text-placeholder); font-variant-numeric: tabular-nums; width: 36px; flex: none; }
.price {
  width: 100%; min-width: 0; height: 30px;
  border: none; outline: none; background: transparent;
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  font-size: 12px; color: var(--color-text-primary);
}
.footer { display: flex; align-items: center; gap: 16px; margin-top: 20px; padding-top: 16px; border-top: 1px solid var(--color-divider); }
</style>
