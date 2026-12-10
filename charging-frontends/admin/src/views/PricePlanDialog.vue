<script setup>
import { ref, computed, onMounted } from 'vue'

const props = defineProps({
  apiBase: String, tenantId: String, stationId: String,
  deviceTypes: { type: Array, default: () => [] }, initialPlan: Object,
})
const emit = defineEmits(['close', 'saved'])

const effectiveNow = ref(true)
const effectiveAt = ref('')
const selectedTypes = ref(props.deviceTypes.map((d) => d.name))
const operator = ref('admin')
const source = ref('manual')
const error = ref('')
const saving = ref(false)

// Segments use minutes from midnight. Dragging changes boundaries while
// keeping the chain contiguous from 00:00 to 24:00.
const segments = ref([])

function fmtMin(m) {
  return `${String(Math.floor(m / 60)).padStart(2, '0')}:${String(m % 60).padStart(2, '0')}`
}

function initSegments() {
  if (props.initialPlan?.segments?.length) {
    segments.value = props.initialPlan.segments.map((s) => ({ ...s }))
    return
  }
  segments.value = [
    { seq: 1, startMin: 0, endMin: 420, period: 'valley', elecPrice: '0.60000', servicePrice: '0.18000' },
    { seq: 2, startMin: 420, endMin: 1440, period: 'flat', elecPrice: '0.88000', servicePrice: '0.15000' },
  ]
}

onMounted(initSegments)

const total = (s) => ((Number(s.elecPrice) || 0) + (Number(s.servicePrice) || 0)).toFixed(4)
const periodLabel = (p) => ({ sharp: '尖', peak: '峰', flat: '平', valley: '谷' }[p] || p)
const periodClass = (p) => ({ sharp: 'tag-danger', peak: 'tag-warning', flat: 'tag-info', valley: 'tag-success' }[p] || 'tag-info')

// --- drag handling on the timeline ---
const track = ref(null)
const dragging = ref(-1) // index of the boundary being dragged

function onDown(e, index) {
  dragging.value = index
  e.preventDefault()
  window.addEventListener('mousemove', onMove)
  window.addEventListener('mouseup', onUp)
}
function onMove(e) {
  if (dragging.value < 0 || !track.value) return
  const rect = track.value.getBoundingClientRect()
  const ratio = Math.max(0, Math.min(1, (e.clientX - rect.left) / rect.width))
  // snap to 30 minutes, keep 30-minute minimum for both neighbours
  let min = Math.round((ratio * 1440) / 30) * 30
  const i = dragging.value
  const prevEnd = i === 0 ? 0 : segments.value[i - 1].endMin
  const nextEnd = segments.value[i].endMin
  min = Math.max(prevEnd + 30, Math.min(min, nextEnd - 30))
  segments.value[i].endMin = min
  if (i + 1 < segments.value.length) segments.value[i + 1].startMin = min
}
function onUp() {
  dragging.value = -1
  window.removeEventListener('mousemove', onMove)
  window.removeEventListener('mouseup', onUp)
}

const bandColors = {
  sharp: '#ef4444', peak: '#f59e0b', flat: '#3b82f6', valley: '#10b981',
}
function bandStyle(seg) {
  return {
    left: `${(seg.startMin / 1440) * 100}%`,
    width: `${((seg.endMin - seg.startMin) / 1440) * 100}%`,
    background: bandColors[seg.period] || bandColors.flat,
  }
}

async function save() {
  error.value = ''
  if (!selectedTypes.value.length) {
    error.value = '请至少选择一个设备类型'
    return
  }
  if (!effectiveNow.value && !effectiveAt.value) {
    error.value = '定时生效请选择时间'
    return
  }
  saving.value = true
  try {
    const body = {
      tenantId: props.tenantId,
      stationId: props.stationId,
      deviceTypes: selectedTypes.value,
      effectiveNow: effectiveNow.value,
      effectiveAt: effectiveNow.value ? '' : new Date(effectiveAt.value).toISOString(),
      source: source.value,
      operator: operator.value,
      segments: segments.value.map((s, i) => ({
        seq: i + 1, startMin: s.startMin, endMin: s.endMin,
        period: s.period,
        elecPrice: String(s.elecPrice), servicePrice: String(s.servicePrice),
      })),
    }
    const res = await fetch(`${props.apiBase}/api/admin/price-plans`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    })
    const json = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(json.error || `HTTP ${res.status}`)
    emit('saved', `定价已保存：${selectedTypes.value.length} 个设备类型，${segments.value.length} 个时段`)
  } catch (e) {
    error.value = `保存失败：${e.message}`
  } finally {
    saving.value = false
  }
}

// Quick actions kept explicit: operators choose the source, no silent overwrite.
function copyFromOther() {
  error.value = '请从历史定价中选择一条记录后使用「详情」复制（即将支持）'
}
function importIndustrial() {
  error.value = '工商业电价导入需配置外部数据源（即将支持）'
}
</script>

<template>
  <div class="modal-mask" @click.self="emit('close')">
    <div class="modal" style="width: 1080px;">
      <div class="modal-head">
        <span>调整定价</span>
        <button class="modal-close" @click="emit('close')">×</button>
      </div>

      <div class="modal-body">
        <p v-if="error" class="error">{{ error }}</p>

        <div class="form-row">
          <label class="form-label required">生效时间</label>
          <div class="opts">
            <label class="radio"><input type="radio" v-model="effectiveNow" :value="true" /> 即时生效</label>
            <label class="radio"><input type="radio" v-model="effectiveNow" :value="false" /> 定时生效</label>
            <input v-if="!effectiveNow" type="datetime-local" v-model="effectiveAt" class="input input-wide" />
          </div>
        </div>

        <div class="form-row">
          <label class="form-label required">设备类型（桩数）</label>
          <div class="opts">
            <label v-for="t in deviceTypes" :key="t.name" class="check">
              <input type="checkbox" :value="t.name" v-model="selectedTypes" /> {{ t.name }} ({{ t.count }})
            </label>
          </div>
        </div>

        <div class="form-row tight">
          <label class="form-label required">设置时间</label>
          <span class="card-subtitle">拖动下方时间条调整时段边界（30 分钟粒度）</span>
        </div>
        <div class="timeline-wrap">
          <div class="hours">
            <span v-for="h in 24" :key="h">{{ h - 1 }}</span>
          </div>
          <div class="timeline" ref="track">
            <div v-for="seg in segments" :key="seg.seq" class="band"
                 :style="bandStyle(seg)" :title="`${fmtMin(seg.startMin)}-${fmtMin(seg.endMin)} ${periodLabel(seg.period)}`">
              <span class="band-label">{{ fmtMin(seg.startMin) }}–{{ fmtMin(seg.endMin) }}</span>
            </div>
            <div v-for="(seg, i) in segments" :key="'h' + i" class="handle"
                 :style="{ left: `${(seg.endMin / 1440) * 100}%` }"
                 @mousedown="onDown($event, i)" v-show="i < segments.length - 1"></div>
          </div>
        </div>

        <div class="form-row tight price-head">
          <label class="form-label required">设置价格</label>
          <div class="quick">
            <button class="btn btn-sm btn-text" @click="importIndustrial">↓ 引用代理工商业电价</button>
            <button class="btn btn-sm btn-text" @click="copyFromOther">⧉ 复制其他场站价格</button>
          </div>
        </div>
        <div class="table-wrap">
          <table class="data-table price-table">
            <thead>
              <tr><th style="width: 60px;">序号</th><th>时间</th><th>时段</th><th class="text-right">电费 (元/kWh)</th><th class="text-right">服务费 (元/kWh)</th><th class="text-right">总单价 (元/kWh)</th></tr>
            </thead>
            <tbody>
              <tr v-for="(seg, i) in segments" :key="seg.seq">
                <td>{{ i + 1 }}</td>
                <td class="mono">{{ fmtMin(seg.startMin) }}~{{ fmtMin(seg.endMin) }}</td>
                <td>
                  <select v-model="seg.period" class="select period-sel" :class="periodClass(seg.period)" style="height: 30px;">
                    <option value="valley">谷</option><option value="flat">平</option>
                    <option value="peak">峰</option><option value="sharp">尖</option>
                  </select>
                </td>
                <td><input v-model="seg.elecPrice" class="input input-mono" style="width: 120px; height: 30px;" /></td>
                <td><input v-model="seg.servicePrice" class="input input-mono" style="width: 120px; height: 30px;" /></td>
                <td class="amount text-right" style="font-weight: 600;">{{ total(seg) }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <div class="modal-footer">
        <button class="btn" @click="emit('close')">取消</button>
        <button class="btn btn-primary" :disabled="saving" @click="save">{{ saving ? '保存中…' : '确定' }}</button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.form-row { display: flex; align-items: flex-start; gap: 16px; margin-bottom: 16px; }
.form-row.tight { margin-bottom: 8px; }
.form-label { width: 130px; flex: none; font-size: 13px; font-weight: 500; color: var(--color-text-primary); padding-top: 8px; }
.form-label.required::before { content: '*'; color: var(--color-danger); margin-right: 4px; }
.opts { display: flex; gap: 18px; flex-wrap: wrap; align-items: center; font-size: 13px; }
.radio, .check { display: inline-flex; align-items: center; gap: 6px; cursor: pointer; color: var(--color-text-regular); }
.check { gap: 4px; }
.quick { display: flex; gap: 8px; }
.timeline-wrap { margin: 0 0 20px 130px; }
.hours { display: flex; justify-content: space-between; font-size: 11px; color: var(--color-text-placeholder); margin-bottom: 6px; padding: 0 2px; }
.hours span { width: 12px; text-align: center; }
.timeline {
  position: relative;
  height: 46px;
  border: 1px solid var(--color-border);
  border-radius: var(--radius-sm);
  background: repeating-linear-gradient(90deg, transparent, transparent calc(100% / 48 - 1px), var(--color-divider) calc(100% / 48 - 1px), var(--color-divider) calc(100% / 48));
}
.band {
  position: absolute;
  top: 4px;
  height: 36px;
  display: flex;
  align-items: center;
  justify-content: center;
  border-radius: 4px;
  color: #fff;
  font-size: 11px;
  opacity: 0.9;
}
.band-label { white-space: nowrap; }
.handle {
  position: absolute;
  top: -3px;
  width: 8px;
  height: 50px;
  background: var(--color-text-primary);
  cursor: ew-resize;
  margin-left: -4px;
  z-index: 2;
  border-radius: 4px;
}
.price-head { align-items: center; }
.price-table { min-width: 0; }
.period-sel.tag-success { color: #059669; }
.period-sel.tag-info { color: #2563eb; }
.period-sel.tag-warning { color: #d97706; }
.period-sel.tag-danger { color: #dc2626; }
</style>
