<script setup>
import { ref, onMounted } from 'vue'

const props = defineProps({ apiBase: String })
const rows = ref([])
async function load() {
  const res = await fetch(`${props.apiBase}/api/admin/audits`)
  const json = await res.json()
  rows.value = json.data || []
}
onMounted(load)
</script>

<template>
  <section>
    <div class="page-header">
      <div>
        <h2 class="page-title">容差自动结算审计</h2>
        <p class="page-desc">金额交叉校验与容差自动放行的完整审计轨迹，逐笔可追溯到 TraceId</p>
      </div>
      <div class="page-actions">
        <button class="btn btn-sm" @click="load">刷新数据</button>
      </div>
    </div>

    <div class="stat-grid">
      <div class="stat-card">
        <div class="stat-icon blue"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M9 12h6m-6 4h6m2 5H7a2 2 0 01-2-2V5a2 2 0 012-2h5.586a1 1 0 01.707.293l5.414 5.414a1 1 0 01.293.707V19a2 2 0 01-2 2z" /></svg></div>
        <div><div class="stat-value">{{ rows.length }}</div><div class="stat-label">审计记录</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon green"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M9 12l2 2 4-4m6 2a9 9 0 11-18 0 9 9 0 0118 0z" /></svg></div>
        <div><div class="stat-value">{{ rows.filter(a => a.chargeAmount && a.platformAmount && a.chargeAmount === a.platformAmount).length }}</div><div class="stat-label">按平台结算</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon purple"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M10.325 4.317c.426-1.756 2.924-1.756 3.35 0a1.724 1.724 0 002.573 1.066c1.543-.94 3.31.826 2.37 2.37a1.724 1.724 0 001.065 2.572c1.756.426 1.756 2.924 0 3.35a1.724 1.724 0 00-1.066 2.573c.94 1.543-.826 3.31-2.37 2.37a1.724 1.724 0 00-2.572 1.065c-.426 1.756-2.924 1.756-3.35 0a1.724 1.724 0 00-2.573-1.066c-1.543.94-3.31-.826-2.37-2.37a1.724 1.724 0 00-1.065-2.572c-1.756-.426-1.756-2.924 0-3.35a1.724 1.724 0 001.066-2.573c-.94-1.543.826-3.31 2.37-2.37.996.608 2.296.07 2.572-1.065z" /><circle cx="12" cy="12" r="3" /></svg></div>
        <div><div class="stat-value">{{ new Set(rows.map(a => a.rule)).size }}</div><div class="stat-label">命中规则数</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon orange"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M13 10V3L4 14h7v7l9-11h-7z" /></svg></div>
        <div><div class="stat-value">T+1</div><div class="stat-label">对账周期</div></div>
      </div>
      <div class="stat-card">
        <div class="stat-icon red"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M15 12a3 3 0 11-6 0 3 3 0 016 0z" /><path d="M2.458 12C3.732 7.943 7.523 5 12 5c4.478 0 8.268 2.943 9.542 7-1.274 4.057-5.064 7-9.542 7-4.477 0-8.268-2.943-9.542-7z" /></svg></div>
        <div><div class="stat-value">100%</div><div class="stat-label">链路可追溯</div></div>
      </div>
    </div>

    <div class="card">
      <div class="card-head">
        <span class="card-title">审计明细</span>
        <span class="card-subtitle">共 {{ rows.length }} 条记录</span>
      </div>
      <div class="table-wrap">
        <table class="data-table">
          <thead><tr><th>流水号</th><th>规则</th><th class="text-right">桩端</th><th class="text-right">平台</th><th class="text-right">差额</th><th class="text-right">实收</th><th>TraceId</th></tr></thead>
          <tbody>
            <tr v-for="a in rows" :key="a.id">
              <td class="mono">{{ a.transactionId }}</td>
              <td><span class="status-tag tag-purple">{{ a.rule }}</span></td>
              <td class="amount text-right">{{ a.pileAmount }}</td>
              <td class="amount text-right">{{ a.platformAmount }}</td>
              <td class="amount text-right">{{ a.diff }}</td>
              <td class="amount text-right">{{ a.chargeAmount }}</td>
              <td class="mono small">{{ a.traceId }}</td>
            </tr>
            <tr v-if="!rows.length"><td colspan="7" class="empty-cell">暂无审计记录</td></tr>
          </tbody>
        </table>
      </div>
    </div>
  </section>
</template>
