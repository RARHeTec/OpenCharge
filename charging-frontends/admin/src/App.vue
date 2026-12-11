<script setup>
import { ref, computed, onMounted } from 'vue'
import { loadTenantConfig } from '@opencharge/shared'
import LiveView from './views/LiveView.vue'
import Orders from './views/Orders.vue'
import Exceptions from './views/Exceptions.vue'
import Audits from './views/Audits.vue'
import Tariffs from './views/Tariffs.vue'
import Stations from './views/Stations.vue'
import PricePlans from './views/PricePlans.vue'
import Users from './views/Users.vue'
import DeviceQR from './views/DeviceQR.vue'

const config = ref(null)
const tab = ref('live')
const apiBase = import.meta.env.VITE_API_BASE || ''

const menus = [
  {
    title: '运营中心',
    items: [
      { key: 'live', label: '充电实况', icon: 'M3 12h4l3-8 4 16 3-8h4' },
      { key: 'orders', label: '充电订单', icon: 'M9 5H7a2 2 0 00-2 2v12a2 2 0 002 2h10a2 2 0 002-2V7a2 2 0 00-2-2h-2M9 5a2 2 0 002 2h2a2 2 0 002-2M9 5a2 2 0 012-2h2a2 2 0 012 2m-6 9l2 2 4-4' },
      { key: 'exceptions', label: '异常单处置', icon: 'M12 8v4m0 4h.01M10.29 3.86L1.82 18a2 2 0 001.71 3h16.94a2 2 0 001.71-3L13.71 3.86a2 2 0 00-3.42 0z' },
      { key: 'audits', label: '容差审计', icon: 'M9 12l2 2 4-4m5.618-4.016A11.955 11.955 0 0112 2.944a11.955 11.955 0 01-8.618 3.04A12.02 12.02 0 003 9c0 5.591 3.824 10.29 9 11.622 5.176-1.332 9-6.03 9-11.622 0-1.042-.133-2.052-.382-3.016z' },
    ],
  },
  {
    title: '资产管理',
    items: [
      { key: 'stations', label: '场站设备', icon: 'M17.657 16.657L13.414 20.9a2 2 0 01-2.828 0l-4.243-4.243a8 8 0 1111.314 0zM15 11a3 3 0 11-6 0 3 3 0 016 0z' },
      { key: 'deviceqr', label: '设备二维码', icon: 'M3 3h7v7H3zM14 3h7v7h-7zM3 14h7v7H3zM14 14h3v3h-3zM18 18h3v3h-3zM21 14v1M14 21h1' },
    ],
  },
  {
    title: '计费配置',
    items: [
      { key: 'tariffs', label: '电价版本', icon: 'M12 8v4l3 3m6-3a9 9 0 11-18 0 9 9 0 0118 0z' },
      { key: 'pricing', label: '设置定价', icon: 'M12 8c-1.657 0-3 .895-3 2s1.343 2 3 2 3 .895 3 2-1.343 2-3 2m0-8c1.11 0 2.08.402 2.599 1M12 8V7m0 1v8m0 0v1m0-1c-1.11 0-2.08-.402-2.599-1M21 12a9 9 0 11-18 0 9 9 0 0118 0z' },
    ],
  },
  {
    title: '用户与权限',
    items: [
      { key: 'users', label: '用户管理', icon: 'M17 21v-2a4 4 0 00-4-4H5a4 4 0 00-4 4v2M9 11a4 4 0 100-8 4 4 0 000 8zM23 21v-2a4 4 0 00-3-3.87M16 3.13a4 4 0 010 7.75' },
    ],
  },
]

const currentLabel = computed(() => {
  for (const g of menus) {
    const hit = g.items.find((i) => i.key === tab.value)
    if (hit) return hit.label
  }
  return '运营中心'
})

const currentGroup = computed(() => {
  const g = menus.find((group) => group.items.some((i) => i.key === tab.value))
  return g ? g.title : '运营中心'
})

onMounted(async () => {
  config.value = await loadTenantConfig({ domain: window.location.hostname, apiBase })
})
</script>

<template>
  <div class="layout">
    <!-- 侧边栏 -->
    <aside class="sidebar">
      <div class="brand">
        <div class="brand-mark">
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
            <path d="M13 2L4.09 13.11a1 1 0 00.77 1.63H11l-1 7.26 8.91-11.11a1 1 0 00-.77-1.63H12l1-7.26z" />
          </svg>
        </div>
        <div class="brand-text">
          <div class="brand-name">{{ config?.name || 'OpenCharge' }}</div>
          <div class="brand-sub">充电运营管理平台</div>
        </div>
      </div>

      <nav class="side-nav">
        <div v-for="group in menus" :key="group.title" class="nav-group">
          <div class="nav-group-title">{{ group.title }}</div>
          <button
            v-for="item in group.items"
            :key="item.key"
            class="nav-item"
            :class="{ active: tab === item.key }"
            @click="tab = item.key"
          >
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
              <path :d="item.icon" />
            </svg>
            <span>{{ item.label }}</span>
          </button>
        </div>
      </nav>

      <div class="sidebar-foot">
        <span class="dot"></span> 系统运行正常 · v0.1.0
      </div>
    </aside>

    <!-- 主区域 -->
    <div class="main">
      <header class="topbar">
        <div class="breadcrumb">
          <span>{{ currentGroup }}</span>
          <span class="sep">/</span>
          <span class="current">{{ currentLabel }}</span>
        </div>
        <div class="topbar-right">
          <span class="env-tag">金额精度 int64 · 交叉校验</span>
          <span class="tenant-chip">{{ config?.name || 'OpenCharge' }}</span>
          <span class="avatar">A</span>
        </div>
      </header>

      <main class="content">
        <div :key="tab" class="page-enter">
          <LiveView v-if="tab === 'live'" :api-base="apiBase" @view-order="tab = 'orders'" />
          <Orders v-else-if="tab === 'orders'" :api-base="apiBase" />
          <Exceptions v-else-if="tab === 'exceptions'" :api-base="apiBase" />
          <Audits v-else-if="tab === 'audits'" :api-base="apiBase" />
          <Tariffs v-else-if="tab === 'tariffs'" :api-base="apiBase" />
          <Stations v-else-if="tab === 'stations'" :api-base="apiBase" />
          <DeviceQR v-else-if="tab === 'deviceqr'" :api-base="apiBase" />
          <Users v-else-if="tab === 'users'" :api-base="apiBase" @view-orders="tab = 'orders'" />
          <PricePlans v-else :api-base="apiBase" />
        </div>
      </main>
    </div>
  </div>
</template>

<style scoped>
.layout { display: flex; min-height: 100vh; min-width: 1200px; }

/* 侧边栏 */
.sidebar {
  position: fixed;
  top: 0;
  left: 0;
  width: 240px;
  height: 100vh;
  display: flex;
  flex-direction: column;
  background: var(--color-bg-sidebar);
  z-index: 20;
}
.brand {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 24px 20px;
  border-bottom: 1px solid rgba(255, 255, 255, 0.08);
}
.brand-mark {
  width: 36px;
  height: 36px;
  flex: none;
  display: flex;
  align-items: center;
  justify-content: center;
  border-radius: var(--radius-md);
  background: var(--color-primary);
  color: #fff;
}
.brand-mark svg { width: 20px; height: 20px; }
.brand-name { font-size: 15px; font-weight: 600; color: #fff; line-height: 1.3; }
.brand-sub { font-size: 11px; color: rgba(255, 255, 255, 0.45); margin-top: 2px; }

.side-nav { flex: 1; overflow-y: auto; padding: 12px 0; }
.nav-group { margin-bottom: 8px; }
.nav-group-title {
  padding: 12px 24px 8px;
  font-size: 11px;
  color: rgba(255, 255, 255, 0.35);
  letter-spacing: 0.5px;
}
.nav-item {
  position: relative;
  display: flex;
  align-items: center;
  gap: 12px;
  width: 100%;
  height: 44px;
  padding: 0 24px;
  border: none;
  background: transparent;
  color: rgba(255, 255, 255, 0.65);
  font-size: 14px;
  text-align: left;
  cursor: pointer;
  transition: all 0.2s ease;
}
.nav-item svg { width: 20px; height: 20px; flex: none; }
.nav-item:hover { background: rgba(255, 255, 255, 0.06); color: #fff; }
.nav-item.active { background: rgba(59, 130, 246, 0.15); color: #fff; }
.nav-item.active::before {
  content: '';
  position: absolute;
  left: 0;
  top: 0;
  bottom: 0;
  width: 3px;
  background: var(--color-primary);
}
.sidebar-foot {
  padding: 16px 24px;
  border-top: 1px solid rgba(255, 255, 255, 0.08);
  font-size: 11px;
  color: rgba(255, 255, 255, 0.35);
}
.dot {
  display: inline-block;
  width: 6px;
  height: 6px;
  margin-right: 6px;
  border-radius: 50%;
  background: var(--color-success);
}

/* 主区域 */
.main { flex: 1; margin-left: 240px; min-width: 0; min-height: 100vh; display: flex; flex-direction: column; }
.topbar {
  position: sticky;
  top: 0;
  z-index: 10;
  height: 56px;
  flex: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 0 24px;
  background: #fff;
  border-bottom: 1px solid var(--color-border-light);
  box-shadow: var(--shadow-sm);
}
.breadcrumb { display: flex; align-items: center; gap: 8px; font-size: 13px; color: var(--color-text-placeholder); }
.breadcrumb .sep { color: #ccc; }
.breadcrumb .current { color: var(--color-text-primary); font-weight: 500; }
.topbar-right { display: flex; align-items: center; gap: 12px; }
.env-tag {
  font-size: 12px;
  color: var(--color-primary);
  background: var(--color-primary-lighter);
  padding: 4px 10px;
  border-radius: 12px;
}
.tenant-chip { font-size: 13px; color: var(--color-text-secondary); }
.avatar {
  width: 32px;
  height: 32px;
  display: flex;
  align-items: center;
  justify-content: center;
  border-radius: 50%;
  background: var(--color-info-light);
  color: var(--color-info);
  font-size: 13px;
  font-weight: 600;
}
.content { flex: 1; padding: 20px 24px; }
</style>
