<script setup>
import { ref, computed, watch, onMounted, nextTick } from 'vue'
import qrcode from 'qrcode-generator'

const props = defineProps({ apiBase: String })

const H5_KEY = 'oc_qr_h5_base'

// On the operator's own machine the H5 dev server is the only reachable copy,
// so default to it; anywhere else the H5 shares the console's domain.
function defaultH5Base() {
  if (typeof window === 'undefined') return ''
  const host = window.location.hostname
  if (/^(localhost|127\.0\.0\.1)$/.test(host)) return 'http://127.0.0.1:5176'
  return window.location.origin
}

const tenantId = ref('T1')
const h5Base = ref(localStorage.getItem(H5_KEY) || defaultH5Base())
const devices = ref([])
const stations = ref([])
const keyword = ref('')
const stationFilter = ref('')
const includeDeviceCode = ref(true)
const loading = ref(false)
const error = ref('')
const notice = ref('')
const selected = ref(new Set())
const printing = ref([])

watch(h5Base, (v) => localStorage.setItem(H5_KEY, v || ''))

function req(path, opts) {
  return fetch(`${props.apiBase}${path}`, opts).then(async (res) => {
    const json = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(json.error || `HTTP ${res.status}`)
    return json
  })
}

async function load() {
  loading.value = true
  try {
    const q = `?tenantId=${encodeURIComponent(tenantId.value)}`
    const [d, s] = await Promise.all([
      req(`/api/admin/devices${q}`),
      req(`/api/admin/stations${q}`).catch(() => ({ data: [] })),
    ])
    devices.value = d.data || []
    stations.value = s.data || []
    selected.value = new Set()
    error.value = ''
  } catch (e) {
    error.value = `加载失败：${e.message}`
  } finally {
    loading.value = false
  }
}

// The local copy of the H5 is not reachable from a phone; say so before an
// operator prints a hundred stickers that all scan to a dead address.
const localOnly = computed(() => /(^|\/\/)(localhost|127\.0\.0\.1)(:|\/|$)/.test(h5Base.value || ''))

function stationName(id) {
  const hit = stations.value.find((s) => s.id === id)
  return hit ? hit.name : id || '未分配场站'
}

function scanURL(deviceId, gunNo) {
  const base = (h5Base.value || '').trim().replace(/\/+$/, '')
  const parts = [
    `tenantId=${encodeURIComponent(tenantId.value)}`,
    `deviceId=${encodeURIComponent(deviceId)}`,
  ]
  if (gunNo) parts.push(`gunNo=${gunNo}`)
  // Hash routing keeps the link valid without a server-side rewrite rule.
  return `${base}/#/pages/index/index?${parts.join('&')}`
}

function svgFor(text) {
  const qr = qrcode(0, 'M')
  qr.addData(text)
  qr.make()
  return qr.createSvgTag({ cellSize: 4, margin: 2, scalable: true })
}

const cards = computed(() => {
  const kw = keyword.value.trim().toLowerCase()
  return devices.value
    .filter((d) => !stationFilter.value || d.stationId === stationFilter.value)
    .filter(
      (d) =>
        !kw ||
        String(d.deviceId).toLowerCase().includes(kw) ||
        stationName(d.stationId).toLowerCase().includes(kw),
    )
    .map((d) => {
      const guns = Math.max(1, Number(d.gunCount) || 1)
      const tiles = []
      if (includeDeviceCode.value) {
        const url = scanURL(d.deviceId, 0)
        tiles.push({ key: 'dev', label: '设备码', url, svg: svgFor(url) })
      }
      for (let g = 1; g <= guns; g += 1) {
        const url = scanURL(d.deviceId, g)
        tiles.push({ key: `gun${g}`, label: `${g} 号枪`, url, svg: svgFor(url) })
      }
      return { ...d, guns, stationName: stationName(d.stationId), tiles }
    })
})

const picked = computed(() => cards.value.filter((c) => selected.value.has(c.deviceId)))
const allPicked = computed(
  () => cards.value.length > 0 && picked.value.length === cards.value.length,
)

function togglePick(id) {
  const s = selected.value
  if (s.has(id)) s.delete(id)
  else s.add(id)
  selected.value = new Set(s)
}

function toggleAll() {
  selected.value = allPicked.value ? new Set() : new Set(cards.value.map((c) => c.deviceId))
}

async function copyURL(url) {
  try {
    await navigator.clipboard.writeText(url)
    notice.value = `已复制：${url}`
  } catch {
    notice.value = `复制失败，请手动选择链接：${url}`
  }
}

async function printCards(list, label) {
  if (!list.length) return
  printing.value = list
  notice.value = `准备打印${label}，共 ${list.length} 台设备`
  await nextTick()
  window.print()
}

function printSelected() {
  printCards(picked.value, '选中设备')
}

function printAll() {
  printCards(cards.value, '当前列表')
}

onMounted(() => {
  load()
  // Printing blocks until the dialog closes; clear the sheet afterwards so it
  // never leaks into a later print of another page.
  window.addEventListener('afterprint', () => {
    printing.value = []
  })
})
</script>

<template>
  <div>
    <div class="page-header">
      <div>
        <div class="page-title">设备二维码</div>
        <div class="page-desc">
          按设备与枪位生成充电二维码，支持单机打印与批量打印。扫描后进入 H5 选枪页，可直接启动充电。
        </div>
      </div>
      <div class="page-actions">
        <button class="btn btn-sm" :disabled="!picked.length" @click="printSelected">
          打印选中（{{ picked.length }}）
        </button>
        <button class="btn btn-primary btn-sm" :disabled="!cards.length" @click="printAll">
          打印当前列表（{{ cards.length }}）
        </button>
      </div>
    </div>

    <div v-if="error" class="error">{{ error }}</div>
    <div v-if="notice" class="notice">{{ notice }}</div>

    <div class="card">
      <div class="filter-bar">
        <div class="filter-item filter-grow">
          <span class="filter-label">H5 访问地址（二维码内容的前缀）</span>
          <input v-model.trim="h5Base" class="input input-mono" placeholder="https://your-domain.com" />
        </div>
        <div class="filter-item">
          <span class="filter-label">租户</span>
          <input v-model.trim="tenantId" class="input input-narrow input-mono" />
        </div>
        <div class="filter-item">
          <span class="filter-label">场站</span>
          <select v-model="stationFilter" class="select">
            <option value="">全部场站</option>
            <option v-for="s in stations" :key="s.id" :value="s.id">{{ s.name }}</option>
          </select>
        </div>
        <div class="filter-item">
          <span class="filter-label">搜索</span>
          <input v-model="keyword" class="input" placeholder="设备号 / 场站名" />
        </div>
        <div class="filter-spacer"></div>
        <button class="btn btn-sm" @click="load">刷新</button>
      </div>

      <div class="qr-options">
        <label class="check">
          <input type="checkbox" :checked="allPicked" @change="toggleAll" />
          <span>全选（{{ picked.length }}/{{ cards.length }}）</span>
        </label>
        <label class="check">
          <input v-model="includeDeviceCode" type="checkbox" />
          <span>同时生成设备码（不带枪号，扫码后选择枪位）</span>
        </label>
        <span v-if="localOnly" class="status-tag tag-warning">
          当前是本机地址，手机扫码打不开
        </span>
        <span v-if="loading" class="dim small">加载中…</span>
      </div>
    </div>

    <div v-if="!cards.length && !loading" class="card empty-cell">
      没有匹配的设备，先到「场站设备」登记设备。
    </div>

    <div class="qr-cards">
      <article
        v-for="c in cards"
        :key="c.deviceId"
        class="qr-card"
        :class="{ picked: selected.has(c.deviceId) }"
      >
        <header class="qr-card-head">
          <label class="check">
            <input
              type="checkbox"
              :checked="selected.has(c.deviceId)"
              @change="togglePick(c.deviceId)"
            />
          </label>
          <div class="qr-card-id">
            <div class="mono qr-device">{{ c.deviceId }}</div>
            <div class="small dim qr-sub" :title="`${c.stationName} · ${c.guns} 把枪 · ${c.protocol || '协议未登记'}`">
              {{ c.stationName }} · {{ c.guns }} 把枪 · {{ c.protocol || '协议未登记' }}
            </div>
          </div>
          <button class="btn btn-sm btn-text" @click="printCards([c], '本机二维码')">打印本机</button>
        </header>

        <div class="qr-grid">
          <figure v-for="t in c.tiles" :key="t.key" class="qr-tile" @click="copyURL(t.url)">
            <div class="qr-svg" v-html="t.svg"></div>
            <figcaption>{{ t.label }}</figcaption>
          </figure>
        </div>
      </article>
    </div>

    <!-- 打印用版式：Teleport 到 body，避免被 .layout 的隐藏规则连带隐藏 -->
    <Teleport to="body">
      <div class="print-sheet">
        <section v-for="c in printing" :key="c.deviceId" class="print-block">
          <h2 class="print-title">{{ c.stationName }} · 设备 {{ c.deviceId }}</h2>
          <div class="print-grid" :style="{ '--qr-cols': Math.min(4, c.tiles.length) }">
            <figure v-for="t in c.tiles" :key="t.key" class="print-tile">
              <div class="print-svg" v-html="t.svg"></div>
              <figcaption>{{ t.label }}</figcaption>
            </figure>
          </div>
          <div class="print-foot">扫码充电 · {{ tenantId }}</div>
        </section>
      </div>
    </Teleport>
  </div>
</template>

<style scoped>
.filter-grow { flex: 1.4; min-width: 260px; }
.filter-bar .input { min-width: 120px; }

.qr-options {
  display: flex;
  align-items: center;
  gap: 20px;
  flex-wrap: wrap;
  padding: 12px 20px;
  border-top: 1px solid var(--color-border-light);
}
.check { display: inline-flex; align-items: center; gap: 8px; font-size: 13px; color: var(--color-text-secondary); cursor: pointer; }
.check input { width: 15px; height: 15px; accent-color: var(--color-primary); cursor: pointer; }

.qr-cards {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(320px, 1fr));
  gap: 16px;
  margin-top: 16px;
}
.qr-card {
  background: var(--color-bg-card, #fff);
  border: 1px solid var(--color-border-light);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-sm);
  overflow: hidden;
  transition: border-color 0.2s ease, box-shadow 0.2s ease;
}
.qr-card.picked { border-color: var(--color-primary); box-shadow: 0 0 0 2px var(--color-primary-lighter); }
.qr-card-head {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 14px 16px;
  border-bottom: 1px solid var(--color-border-light);
}
.qr-card-id { flex: 1; min-width: 0; }
.qr-device { font-size: 14px; font-weight: 600; color: var(--color-text-primary); }
.qr-sub { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }

.qr-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(96px, 1fr));
  gap: 12px;
  padding: 16px;
}
.qr-tile {
  margin: 0;
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 6px;
  padding: 8px;
  border: 1px solid var(--color-border-light);
  border-radius: var(--radius-md);
  background: #fff;
  cursor: pointer;
  transition: border-color 0.2s ease;
}
.qr-tile:hover { border-color: var(--color-primary); }
.qr-svg { width: 100%; aspect-ratio: 1; }
.qr-svg :deep(svg) { width: 100%; height: 100%; display: block; }
.qr-tile figcaption { font-size: 11px; color: var(--color-text-secondary); text-align: center; line-height: 1.3; white-space: nowrap; }

/* 屏幕上看不到的打印版式，只由 @media print 打开 */
.print-sheet { display: none; }
.print-block { break-inside: avoid; page-break-inside: avoid; margin-bottom: 8mm; }
.print-title { font-size: 13pt; margin: 0 0 4mm; color: #000; }
.print-grid {
  display: grid;
  /* Fixed 38mm cells keep every sticker the same size across devices; a 1fr
     grid stretched two-code devices into half-page-wide gaps. */
  grid-template-columns: repeat(var(--qr-cols, 4), 38mm);
  justify-content: start;
  gap: 6mm;
}
.print-tile { margin: 0; text-align: center; }
.print-svg { width: 38mm; height: 38mm; margin: 0 auto; }
.print-svg :deep(svg) { width: 100%; height: 100%; display: block; }
.print-tile figcaption { font-size: 10pt; margin-top: 2mm; color: #000; }
.print-foot { margin-top: 3mm; font-size: 8pt; color: #666; }

@page { size: A4; margin: 12mm; }

@media print {
  /* The console itself must not print. Hiding #app (not just .layout) matters:
     #app keeps height:100%, which would push the sheet onto a second page. */
  :global(#app) { display: none !important; }
  .print-sheet { display: block !important; }
  .print-block:last-child { margin-bottom: 0; }
}
</style>
