<template>
  <view class="page">
    <view v-if="deviceMode" class="card gun-card">
      <view class="gun-head">
        <text class="gun-title">{{ stationName || '充电场站' }}</text>
        <text class="badge badge-info">{{ gunCount }} 把枪</text>
      </view>
      <view class="gun-meta">
        <text>设备 {{ deviceId || '—' }}</text>
        <text>请选择充电枪</text>
      </view>
    </view>

    <view v-else class="card gun-card">
      <view class="gun-head">
        <text class="gun-title">{{ gun.stationName || '充电场站' }}</text>
        <text :class="['badge', badgeClass]">{{ statusText }}</text>
      </view>
      <view class="gun-meta">
        <text>设备 {{ gun.deviceId || '—' }}</text>
        <text>枪号 {{ gun.gunNo || '—' }}</text>
      </view>
      <text v-if="gunCount > 1" class="switch-link" @click="backToGuns">切换其他枪 ›</text>
    </view>

    <view v-if="deviceMode" class="card">
      <view class="section-title">选择充电枪</view>
      <view v-for="g in guns" :key="g.gunNo" class="gun-row" @click="selectGun(g)">
        <view class="gun-row-head">
          <text class="gun-row-title">{{ g.gunNo }} 号枪</text>
          <text :class="['badge', badgeOf(g.stage)]">{{ labelOf(g.stage) }}</text>
        </view>
        <view class="gun-row-meta">
          <text class="gun-row-note">{{ gunNote(g) }}</text>
          <text class="chevron">选择 ›</text>
        </view>
      </view>
    </view>

    <view v-if="accountDisabled" class="card banned-card">
      <view class="banned-head">
        <text class="banned-title">账号已被禁用</text>
        <text class="badge badge-danger">无法充电</text>
      </view>
      <text class="banned-note">启动充电、充值、修改设置都会被拒绝，余额与已有订单不受影响，请联系场站运营人员恢复。</text>
      <text v-if="statusReason" class="banned-reason">禁用原因：{{ statusReason }}</text>
    </view>

    <view v-if="alert" :class="['alert', alert.level]">{{ alert.text }}</view>

    <!-- 电价卡：当前时段单价（电费 + 服务费）与全天时段，金额与时区都由服务端裁定 -->
    <view v-if="priceNow" class="card price-card">
      <view class="price-head">
        <text class="section-title">充电价格</text>
        <text class="price-zone">按度计费</text>
      </view>
      <view class="price-now">
        <view class="price-now-head">
          <text class="badge badge-info">当前时段 {{ priceNow.timeRange }}</text>
          <text :class="['period', 'period-' + priceNow.period]">{{ priceNow.periodLabel }}</text>
        </view>
        <view class="price-now-main">
          <text class="price-currency">¥</text>
          <text class="price-value">{{ priceNow.totalPrice }}</text>
          <text class="price-per">/度</text>
        </view>
        <view class="price-split">
          <text class="split-item">电费 ¥{{ priceNow.elecPrice }}</text>
          <text class="split-dot">·</text>
          <text class="split-item">服务费 ¥{{ priceNow.servicePrice }}</text>
        </view>
        <text class="price-note">跨时段充电按各时段实际用电量分别计价，最终以账单为准</text>
      </view>
      <view v-if="otherSegments.length" class="price-list">
        <view class="price-list-head" @click="priceOpen = !priceOpen">
          <text class="row-label">其他时段</text>
          <text class="chevron">{{ priceOpen ? '收起' : '全部时段 ›' }}</text>
        </view>
        <view v-for="s in visibleSegments" :key="s.seq" class="price-row">
          <text class="price-row-time">{{ s.timeRange }}</text>
          <text :class="['period', 'period-' + s.period]">{{ s.periodLabel }}</text>
          <view class="price-row-right">
            <text class="price-row-total">¥{{ s.totalPrice }}</text>
            <text class="price-row-sub">电 {{ s.elecPrice }} + 服 {{ s.servicePrice }}</text>
          </view>
        </view>
      </view>
    </view>

    <!-- 余额常驻显示：不插枪也能看余额、随时充值；充电中充值会下发到桩 -->
    <view v-if="token" class="card wallet-card">
      <view class="wallet-head">
        <text class="wallet-label">账户余额</text>
        <text v-if="stage === 'charging'" class="badge badge-ok">充电中</text>
      </view>
      <view class="wallet-body">
        <text class="wallet-amount">¥{{ balanceYuan }}</text>
        <view class="wallet-actions">
          <!-- 禁用账号的充值会被服务端拒绝，按钮直接收起，避免点了没反应 -->
          <button v-if="!accountDisabled" class="btn-recharge" @click="toggleRecharge">
            {{ rechargeOpen ? '收起' : '充值余额' }}
          </button>
          <!-- 提现入口常驻：即使当前不可提，也让用户看到原因，而不是找不到入口 -->
          <button v-if="!accountDisabled" class="btn-withdraw" @click="toggleWithdraw">
            {{ withdrawOpen ? '收起' : '提现' }}
          </button>
        </view>
      </view>
      <text class="wallet-note">{{ walletNote }}</text>
    </view>

    <!-- 余额够用时不逼用户先选金额；想充值仍可从上方「充值余额」展开面板 -->
    <view v-if="!deviceMode && !accountDisabled && (rechargeOpen || ((stage === 'plugged' || stage === 'paying') && !hasBalance))" class="card">
      <view class="section-head">
        <text class="section-title">选择充值金额</text>
        <text
          v-if="rechargeOpen && stage !== 'plugged' && stage !== 'paying'"
          class="close-link"
          @click="toggleRecharge"
        >收起</text>
      </view>
      <view class="amount-grid">
        <view
          v-for="item in amounts"
          :key="item"
          :class="['amount', { active: amount === item }]"
          @click="chooseAmount(item)"
        >¥{{ item }}</view>
        <view
          :class="['amount', 'custom', { active: amount === 'custom', open: customOpen }]"
          @click="toggleCustom"
        >{{ customLabel }}</view>
      </view>
      <view v-if="customOpen" class="custom-row">
        <text class="currency">¥</text>
        <input
          class="custom-input"
          type="digit"
          v-model="customAmount"
          placeholder="10 - 500"
          maxlength="6"
          :focus="customFocus"
          @input="onCustomInput"
          @blur="onCustomBlur"
        />
        <text class="custom-tip">输入即生效</text>
      </view>
    </view>

    <!-- 提现面板：金额与原因都由服务端裁决，页面只负责显示「能提多少、为什么不能提」 -->
    <view v-if="withdrawOpen && !accountDisabled && token" class="card withdraw-card">
      <view class="section-head">
        <text class="section-title">余额提现</text>
        <text class="close-link" @click="toggleWithdraw">收起</text>
      </view>
      <view class="withdraw-available">
        <text class="withdraw-label">可提现</text>
        <text class="withdraw-amount">¥{{ withdrawCfg ? withdrawCfg.availableYuan : '—' }}</text>
      </view>
      <text v-if="withdrawBlocked" class="withdraw-blocked">{{ withdrawBlocked }}</text>
      <view v-else class="custom-row">
        <text class="currency">¥</text>
        <input
          class="custom-input"
          type="digit"
          v-model="withdrawAmount"
          :placeholder="'最低 ' + withdrawCfg.minYuan + '，最多 ' + withdrawCfg.availableYuan"
          maxlength="8"
          @input="onWithdrawInput"
        />
        <text class="custom-tip" @click="fillAllWithdraw">全部</text>
      </view>
      <text class="withdraw-note">{{ withdrawTip }}</text>
      <button
        class="btn-primary"
        :class="{ 'btn-disabled': !canSubmitWithdraw }"
        :disabled="!canSubmitWithdraw"
        :loading="withdrawBusy"
        @click="submitWithdraw"
      >{{ withdrawCfg && withdrawCfg.reviewEnabled ? '提交提现申请（需审核）' : '提交提现申请' }}</button>
      <text v-if="withdrawMsg" class="withdraw-msg">{{ withdrawMsg }}</text>

      <view class="records">
        <view class="records-head" @click="recordsOpen = !recordsOpen">
          <text class="row-label">提现记录</text>
          <text class="chevron">{{ recordsOpen ? '收起' : '展开' }}</text>
        </view>
        <view v-if="recordsOpen">
          <view v-for="r in withdrawRecords" :key="r.id" class="record-row">
            <view>
              <text class="record-amount">¥{{ r.amountYuan }}</text>
              <text class="record-time">{{ shortTime(r.createdAt) }}</text>
              <text v-if="r.reviewNote" class="record-note">{{ r.reviewNote }}</text>
            </view>
            <view class="record-right">
              <text :class="['badge', withdrawBadge(r.status)]">{{ r.statusText }}</text>
              <text
                v-if="r.status === 'pending_review'"
                class="record-cancel"
                @click="cancelWithdraw(r.id)"
              >撤销</text>
            </view>
          </view>
          <text v-if="!withdrawRecords.length" class="record-empty">暂无提现记录</text>
        </view>
      </view>
    </view>

    <view class="card action-card">
      <!-- 底部常驻当前单价：用户在按下启动前最后看到的就是这个总价 -->
      <view v-if="priceNow" class="price-strip">
        <view class="strip-main">
          <text class="price-currency">¥</text>
          <text class="strip-value">{{ priceNow.totalPrice }}</text>
          <text class="price-per">/度</text>
        </view>
        <text class="strip-sub">电费 {{ priceNow.elecPrice }} + 服务费 {{ priceNow.servicePrice }}</text>
      </view>
      <button v-if="deviceMode" class="btn-primary" :loading="busy" @click="loadDevice">刷新枪状态</button>
      <button
        v-else
        :class="['btn-primary', { 'btn-disabled': accountDisabled }]"
        :loading="busy"
        :disabled="accountDisabled"
        @click="onPrimary"
      >{{ primaryLabel }}</button>
      <button
        v-if="!deviceMode"
        :class="['btn-secondary', { 'btn-disabled': accountDisabled }]"
        :disabled="accountDisabled"
        @click="onCardStart"
      >刷卡充电</button>
      <text v-if="!deviceMode && cardHint && !accountDisabled" class="hint">{{ cardHint }}</text>
    </view>

    <view class="card account-card">
      <view v-if="nickname" class="user-row">
        <image v-if="avatar" class="avatar" :src="avatar" mode="aspectFill"></image>
        <view v-else class="avatar avatar-phantom">{{ nickname.charAt(0) }}</view>
        <text class="nickname">{{ nickname }}</text>
        <text class="user-tag">微信用户</text>
      </view>
      <view class="row">
        <view>
          <text class="row-label">我的卡号</text>
          <text class="card-no">{{ cardNo || '授权后自动生成' }}</text>
        </view>
        <text class="copy" @click="copyCard">复制</text>
      </view>
      <view class="row" @click="settingsOpen = !settingsOpen">
        <text class="row-label">设置</text>
        <text class="chevron">{{ settingsOpen ? '收起' : '展开' }}</text>
      </view>
      <view v-if="settingsOpen" class="setting-row">
        <view>
          <text class="row-label">启用刷卡启动充电</text>
          <text class="setting-note">关闭时「刷卡充电」仅提示，不发起启动</text>
        </view>
        <switch :checked="cardStartEnabled" color="#3b82f6" @change="onSwitch" />
      </view>
    </view>
  </view>
</template>

<script>
export default {
  data() {
    return {
      apiBase: uni.getStorageSync('oc_api_base') || 'http://127.0.0.1:8081',
      tenantId: 'T1',
      deviceId: '',
      gunNo: 0,
      gun: { deviceId: '', gunNo: 0, stationName: '', status: '', plugged: false },
      // 设备码（二维码只带 deviceId）先拉全部枪，选枪后再进单枪流程。
      deviceMode: false,
      guns: [],
      gunCount: 0,
      stationName: '',
      stage: 'auth',
      alert: null,
      busy: false,
      amounts: [10, 20, 50, 100],
      amount: 20,
      // 记住上一个预设金额，自定义金额被清空或非法时回退到它，保证页面上永远有一个可见的选中项。
      lastPresetAmount: 20,
      customOpen: false,
      customAmount: '',
      customFocus: false,
      balanceYuan: '0.00',
      // 起充判断只认整数分，不用字符串做大小比较；门槛由服务端下发。
      balanceCents: 0,
      minStartCents: 100,
      token: '',
      cardNo: '',
      nickname: '',
      avatar: '',
      wxAppid: '',
      wxDevMode: false,
      cardStartEnabled: false,
      // 账号状态由设置接口下发；被禁用时页面一级就要说清楚，而不是等用户点启动才报错。
      accountStatus: '',
      statusReason: '',
      settingsOpen: false,
      pollToken: 0,
      order: null,
      // 充值面板与「插枪流程」解耦：站在充电中/未插枪也能独立展开充值。
      rechargeOpen: false,
      // 充值发起前的阶段，支付结束后按它回到原状态（充电中不能被改成待启动）。
      prevStage: '',
      // 提现：可提现额、冻结与理由全部由 /api/c/withdraw/config 下发，
      // 页面不自算金额，避免与服务端口径漂移。
      withdrawOpen: false,
      withdrawCfg: null,
      withdrawAmount: '',
      withdrawBusy: false,
      withdrawMsg: '',
      withdrawRecords: [],
      recordsOpen: false,
      // 电价：服务端按场站时区算出「当前时段」，页面只做展示。
      // 为空时不渲染价格卡，绝不前端猜价——猜错会让用户按错误单价预算。
      price: null,
      priceOpen: false,
      priceTimer: null
    }
  },

  computed: {
    accountDisabled() {
      return this.accountStatus === 'disabled'
    },
    // 余额够门槛就能直接起充，不必先走一遍支付。
    hasBalance() {
      return this.balanceCents >= this.minStartCents
    },
    walletNote() {
      if (this.accountDisabled) return '账号已被禁用，充值暂不可用；余额仍会保留'
      if (this.stage === 'charging') {
        return '充电中充值成功后，新余额会自动下发到充电桩，可继续充电'
      }
      if (this.hasBalance) {
        return '余额可直接启动充电；按实际充电量结算，剩余余额保留'
      }
      const min = (this.minStartCents / 100).toFixed(2)
      return `余额低于 ¥${min} 无法启动充电；充值实时到账`
    },
    // 手动展开的充值面板（充电中/未插枪）需要借用主按钮发起支付；
    // 支付确认阶段 (paying) 不算，那时主按钮是「确认支付结果」。
    rechargeFlow() {
      return this.rechargeOpen && this.stage !== 'paying' && !this.accountDisabled
    },
    primaryLabel() {
      if (this.accountDisabled) return '账号已禁用'
      // 充值按钮直接带上金额，用户改完自定义金额不用回看磁贴也能确认付多少。
      // 「充电中/未插枪时手动展开的充值面板」同样要把主按钮借给充值，
      // 否则面板能选金额却没有入口发起支付。
      // 插枪且余额够：主按钮直接给「开始充电」，充值改为钱包卡上的独立入口。
      // 若用户手动展开了充值面板，主按钮仍借给支付，避免面板没有提交入口。
      if (this.stage === 'plugged' && this.hasBalance && !this.rechargeFlow) {
        return '开始充电'
      }
      if (this.stage === 'plugged' || this.rechargeFlow) {
        const value = this.amount === 'custom' ? Number(this.customAmount) : this.amount
        return this.validAmount(value) ? `确认充值 ¥${value}` : '确认充值'
      }
      return {
        auth: '微信授权',
        select: '刷新枪状态',
        unplug: '刷新枪状态',
        offline: '重新检测',
        plugged: '确认充值',
        paying: '确认支付结果',
        ready: '开始充电',
        starting: '模拟启动成功',
        charging: '刷新枪状态',
        invalid: '重新扫码'
      }[this.stage] || '刷新枪状态'
    },
    // 磁贴即金额显示位：选中/编辑中显示实际数值，否则退回「自定义」文案。
    customLabel() {
      const raw = String(this.customAmount || '')
      const shown = this.validAmount(Number(raw)) && (this.amount === 'custom' || this.customOpen)
      return shown ? `¥${raw}` : '自定义'
    },
    statusText() {
      return this.labelOf(this.stage)
    },
    badgeClass() {
      return this.badgeOf(this.stage)
    },
    cardHint() {
      return this.cardStartEnabled ? '刷卡模式：请刷卡或 NFC 贴近读卡区' : ''
    },
    // 服务端已经算好「能不能提」；页面只把它的理由原样展示。
    withdrawBlocked() {
      if (!this.withdrawCfg) return ''
      return this.withdrawCfg.canWithdraw ? '' : (this.withdrawCfg.blockedReason || '当前暂不可提现')
    },
    canSubmitWithdraw() {
      const cfg = this.withdrawCfg
      if (!cfg || !cfg.canWithdraw || this.withdrawBusy) return false
      const cents = this.yuanToCents(this.withdrawAmount)
      return cents >= this.yuanToCents(cfg.minYuan) && cents <= Number(cfg.availableCents || 0)
    },
    withdrawTip() {
      const cfg = this.withdrawCfg
      if (!cfg) return '正在读取可提现额度'
      if (cfg.onHoldYuan && cfg.onHoldYuan !== '0.00') {
        return '本次充电已下发 ¥' + cfg.onHoldYuan + ' 到充电桩，这部分结束充电后才可提现'
      }
      return '原路退回微信：零钱实时到账，银行卡 1-3 个工作日；赠送余额与人工充值不支持退回'
    },
    // 只有拿到当前时段才算「有价可显示」，否则整张价格卡不出现。
    priceNow() {
      const p = this.price
      return p && p.source === 'plan' && p.current ? p.current : null
    },
    otherSegments() {
      const p = this.price
      if (!p || !p.segments) return []
      return p.segments.filter((s) => !s.current)
    },
    visibleSegments() {
      return this.priceOpen ? this.otherSegments : this.otherSegments.slice(0, 4)
    }
  },

  onLoad(options) {
    // #ifdef H5
    // 公网域名下 127.0.0.1 指向手机自己，必须改用同源相对路径，
    // 由本机分流反代把 /api/* 转发到网关。
    if (!uni.getStorageSync('oc_api_base')) {
      const host = window.location.hostname
      this.apiBase = /^(localhost|127\.0\.0\.1)$/.test(host) ? 'http://127.0.0.1:8081' : ''
    }
    // #endif
    // 微信 OAuth 回调：code 可能落在 hash query，也可能被微信追加到 URL search。
    // 业务参数优先从 storage 恢复（跳授权前暂存）。
    // #ifdef H5
    // 扫码链接有两种写法：history 形式 /pages/index/index?a=b，以及 hash 形式
    // #/pages/index/index?a=b。路由没解析到的参数统一从地址栏补齐，避免
    // 换一种链接形态就提示「二维码无效」。
    if (typeof window !== 'undefined') {
      const fromURL = {}
      const hash = window.location.hash || ''
      const sources = [
        (window.location.search || '').replace(/^\?/, ''),
        hash.indexOf('?') >= 0 ? hash.slice(hash.indexOf('?') + 1) : ''
      ]
      sources.forEach((s) => {
        s.split('&').forEach((pair) => {
          if (!pair) return
          const i = pair.indexOf('=')
          const k = decodeURIComponent(i < 0 ? pair : pair.slice(0, i))
          const v = i < 0 ? '' : decodeURIComponent(pair.slice(i + 1))
          if (k && fromURL[k] === undefined) fromURL[k] = v
        })
      })
      Object.keys(fromURL).forEach((k) => {
        if (options[k] === undefined || options[k] === '') options[k] = fromURL[k]
      })
    }
    let wxCode = options.code || ''
    if (!wxCode && typeof window !== 'undefined' && window.location.search) {
      try {
        wxCode = new URLSearchParams(window.location.search).get('code') || ''
      } catch (e) {
        wxCode = ''
      }
    }
    if (wxCode) {
      const pending = uni.getStorageSync('oc_wx_pending') || {}
      this.tenantId = pending.tenantId || options.state || this.tenantId
      this.deviceId = pending.deviceId || options.deviceId || ''
      this.gunNo = Number(pending.gunNo || options.gunNo || 0)
      uni.removeStorageSync('oc_wx_pending')
      // 清掉地址栏中的 code：微信 code 仅能使用一次，避免刷新重复消费
      try {
        const cleanHash = (window.location.hash || '').replace(/[?&]code=[^&]*/g, '')
        window.history.replaceState(null, '', window.location.pathname + cleanHash)
      } catch (e) {}
      this.exchangeCode(wxCode)
      return
    }
    // #endif
    this.tenantId = options.tenantId || this.tenantId
    this.deviceId = options.deviceId || ''
    this.gunNo = Number(options.gunNo || 0)
    this.token = uni.getStorageSync('oc_c_token') || ''
    if (!this.deviceId) {
      this.stage = 'invalid'
      this.setAlert('二维码无效或已过期，请重新扫码', 'danger')
      return
    }
    // 拉取公众号配置（appid 来自后端 env，前端不硬编码）。
    this.loadOAuthConfig()
    if (this.token) {
      // 电价与账号状态互不依赖：并行拉取，价格卡不必等余额接口返回。
      this.loadPrice()
      // 先取账号状态再判断枪状态：否则两个请求并发，后返回的枪状态会把
      // 禁用账号的提示覆盖成「枪已插好，请选择金额」这种它做不到的动作。
      this.loadSettings().then(() => {
        if (this.gunNo > 0) {
          this.loadConnector()
        } else {
          // 设备码只带 deviceId：先展示该设备下的全部枪，选枪后再进单枪流程。
          this.loadDevice()
        }
      })
    }
  },

  // 从微信支付或后台切回页面时重拉余额：支付到账可能发生在后台期间。
  // 只在「启动中」顺便刷新枪状态，避免把刚给的到账提示覆盖成枪状态文案。
  onShow() {
    if (!this.token || this.busy) return
    // 时段可能跨过边界（例如 11:00 进入平段），回页面时重取一次价格。
    this.loadPrice()
    this.loadSettings().then(() => {
      if (this.stage === 'starting' && this.gunNo > 0 && !this.deviceMode) {
        this.loadConnector()
      }
    })
  },

  onUnload() {
    if (this.priceTimer) {
      clearTimeout(this.priceTimer)
      this.priceTimer = null
    }
  },

  methods: {
    // 状态文案与配色只在这里维护，单枪卡片和多枪列表共用一套词表。
    labelOf(stage) {
      return {
        auth: '待授权', select: '待选枪', unplug: '未插枪',
        plugged: '占位（已插枪）', paying: '充值中', ready: '待启动',
        starting: '启动中', charging: '充电中', faulted: '故障',
        offline: '设备离线', invalid: '不可用'
      }[stage] || '未知'
    },

    badgeOf(stage) {
      return {
        auth: 'badge-warn', select: 'badge-info', unplug: 'badge-warn',
        plugged: 'badge-ok', paying: 'badge-info', ready: 'badge-info',
        starting: 'badge-info', charging: 'badge-ok', faulted: 'badge-danger',
        offline: 'badge-danger', invalid: 'badge-danger'
      }[stage] || 'badge-info'
    },

    gunNote(g) {
      if (g.stage === 'charging') {
        return '充电中 ' + (Number(g.energyWh || 0) / 1000).toFixed(2) + ' kWh'
      }
      return {
        plugged: '枪已插好，可直接启动',
        unplug: '请插枪后再启动',
        faulted: '该枪故障，暂不可用',
        offline: '离线，稍后重试'
      }[g.stage] || ''
    },

    setAlert(text, level) {
      this.alert = text ? { text, level: level || 'warn' } : null
    },

    request(path, method, data) {
      return new Promise((resolve, reject) => {
        uni.request({
          url: this.apiBase + path,
          method: method || 'GET',
          data: data || {},
          header: {
            'Content-Type': 'application/json',
            Authorization: this.token ? 'Bearer ' + this.token : ''
          },
          success: (res) => {
            if (res.statusCode === 401) {
              this.token = ''
              this.stage = 'auth'
              uni.removeStorageSync('oc_c_token')
              reject(new Error('auth'))
              return
            }
            if (res.statusCode < 200 || res.statusCode >= 300) {
              const payload = res.data || {}
              const err = new Error(payload.error || ('http ' + res.statusCode))
              err.code = payload.code || ''
              // 任何写操作被服务端以 user_disabled 拒绝时，立刻把横幅点亮，
              // 不依赖用户重新进页面才看到状态。
              if (res.statusCode === 403 && err.code === 'user_disabled') {
                this.accountStatus = 'disabled'
                this.stage = this.stage === 'paying' ? 'plugged' : this.stage
              }
              reject(err)
              return
            }
            resolve(res.data)
          },
          fail: () => reject(new Error('network'))
        })
      })
    },

    async loadOAuthConfig() {
      try {
        const cfg = await this.request('/api/c/oauth/config', 'GET')
        this.wxAppid = cfg.appid || ''
        this.wxDevMode = !!cfg.devMode
      } catch (e) {
        this.wxDevMode = true
      }
    },

    // 微信网页授权：跳转到 snsapi_userinfo 授权页，回调后 onLoad 收到 code。
    // #ifdef H5
    wxAuthorize() {
      if (!this.wxAppid) {
        this.setAlert('公众号未配置，请使用 dev 授权', 'warn')
        return
      }
      const isWechat = /MicroMessenger/i.test(navigator.userAgent)
      if (!isWechat) {
        this.setAlert('请在微信内打开以完成授权', 'warn')
        return
      }
      uni.setStorageSync('oc_wx_pending', {
        tenantId: this.tenantId, deviceId: this.deviceId, gunNo: this.gunNo
      })
      // redirect_uri 使用干净的页面地址：业务参数已存入 storage，
      // 避免 hash 中的 ?/& 使微信追加的 code 落点不可控。
      const redirect = window.location.origin + window.location.pathname
      const q = [
        'appid=' + encodeURIComponent(this.wxAppid),
        'redirect_uri=' + encodeURIComponent(redirect),
        'response_type=code',
        'scope=snsapi_userinfo',
        'state=' + encodeURIComponent(this.tenantId),
        '#wechat_redirect'
      ].join('&')
      window.location.href = 'https://open.weixin.qq.com/connect/oauth2/authorize?' + q
    },
    // #endif

    // 用 code 换 token（微信授权回调或 dev 假 code 都走这里）。
    async exchangeCode(code) {
      this.busy = true
      this.setAlert('', '')
      try {
        const res = await this.request('/api/c/auth/wechat', 'POST', {
          code, tenantId: this.tenantId
        })
        this.token = res.token
        this.cardNo = res.cardNo
        this.nickname = res.nickname || ''
        this.avatar = res.avatar || ''
        uni.setStorageSync('oc_c_token', this.token)
        await this.loadSettings()
        if (this.gunNo > 0) {
          await this.loadConnector()
        } else {
          await this.loadDevice()
        }
      } catch (e) {
        if (e.message === 'auth') {
          this.setAlert('微信授权已失效，请点下方按钮重新授权', 'warn')
        } else if (e.message === 'network') {
          this.setAlert('网络异常，无法完成授权，请检查网络后重试', 'danger')
        } else {
          this.stage = 'auth'
          this.setAlert('微信授权失败：' + (e.message || '未知错误'), 'danger')
        }
      } finally {
        this.busy = false
      }
    },

    async doAuth() {
      this.setAlert('', '')
      // #ifdef MP-WEIXIN
      // 小程序：uni.login 拿 code。
      const login = await new Promise((resolve, reject) => {
        uni.login({ provider: 'weixin', success: resolve, fail: reject })
      })
      await this.exchangeCode(login.code)
      return
      // #endif
      // #ifndef MP-WEIXIN
      // H5：配置了公众号且在微信内 → 跳网页授权；否则用 dev code。
      // #ifdef H5
      if (!this.wxDevMode && this.wxAppid) {
        await this.loadOAuthConfig()
        if (!this.wxDevMode && this.wxAppid) {
          this.wxAuthorize()
          return
        }
      }
      // #endif
      await this.exchangeCode(uni.getStorageSync('oc_dev_wechat_code') || ('dev-' + Date.now()))
      // #endif
    },

    // 电价由服务端按场站时区算好当前时段；页面不做任何单价换算。
    async loadPrice() {
      if (!this.token || !this.deviceId) return
      try {
        const res = await this.request(
          '/api/c/price?deviceId=' + encodeURIComponent(this.deviceId), 'GET')
        this.price = res.price || null
        this.schedulePriceRefresh()
      } catch (e) {
        // 价格只是展示信息，失败时不打扰用户；已有价格保留到下次刷新。
      }
    },

    // 只在时段切换的那一刻刷新一次，不轮询：电价一天最多变几次。
    schedulePriceRefresh() {
      if (this.priceTimer) {
        clearTimeout(this.priceTimer)
        this.priceTimer = null
      }
      const next = this.price && this.price.nextChangeInSec
        ? Number(this.price.nextChangeInSec) : 0
      // 多等 3 秒，避免正好卡在边界上又取回上一个时段。
      if (next > 0 && next < 6 * 3600) {
        this.priceTimer = setTimeout(() => {
          this.priceTimer = null
          this.loadPrice()
        }, (next + 3) * 1000)
      }
    },

    async loadSettings() {
      try {
        const res = await this.request('/api/c/user/settings', 'GET')
        this.cardNo = res.cardNo
        this.nickname = res.nickname || this.nickname
        this.avatar = res.avatar || this.avatar
        this.cardStartEnabled = !!res.cardStartEnabled
        this.balanceYuan = res.balanceYuan
        // 老版本服务端可能没有这两个字段，用当前默认值兜底（100 分 = ¥1）。
        this.balanceCents = Number(res.balanceCents || 0)
        this.minStartCents = Number(res.minStartCents || 100)
        this.accountStatus = res.status || this.accountStatus
        this.statusReason = res.statusReason || ''
        if (this.accountStatus === 'disabled') this.setAlert('', '')
      } catch (e) {
        // 401 is handled inside request(); other failures are non-fatal here.
      }
    },

    async loadConnector() {
      this.busy = true
      try {
        const res = await this.request(
          '/api/c/connector?deviceId=' + encodeURIComponent(this.deviceId) +
          '&gunNo=' + this.gunNo, 'GET')
        this.gun = {
          deviceId: res.deviceId, gunNo: res.gunNo,
          stationName: res.stationName, status: res.status, plugged: res.plugged
        }
        this.stage = res.stage
        if (res.stage === 'unplug') {
          this.setAlert('请插入充电枪。枪插入后状态变为占位，才能开始充电', 'warn')
        } else if (res.stage === 'plugged') {
          // 禁用账号没有「选择金额」这一步，横幅已经说明原因，不再重复诱导。
          if (this.accountDisabled) {
            this.setAlert('', '')
          } else if (this.hasBalance) {
            this.setAlert(`枪已插好，余额 ¥${this.balanceYuan}，可直接开始充电`, '')
          } else {
            this.setAlert('枪已插好，请选择金额', '')
          }
        } else if (res.stage === 'charging') {
          this.setAlert('已进入充电状态', '')
        } else if (res.stage === 'faulted') {
          this.setAlert('该充电枪故障，请选择其他枪', 'danger')
        } else if (res.stage === 'offline') {
          this.setAlert('设备当前离线，请稍后再试', 'danger')
        } else {
          this.setAlert('', '')
        }
      } catch (e) {
        if (e.message === 'network') {
          this.setAlert('网络异常，请检查连接后重试', 'danger')
        } else if (e.message !== 'auth') {
          this.setAlert('二维码无效或已过期，请重新扫码', 'danger')
          this.stage = 'invalid'
        }
      } finally {
        this.busy = false
      }
    },

    // 设备码入口：一次拿到该设备所有枪的状态，渲染选枪列表。
    async loadDevice() {
      this.busy = true
      try {
        const res = await this.request(
          '/api/c/device?deviceId=' + encodeURIComponent(this.deviceId), 'GET')
        this.stationName = res.stationName || ''
        this.guns = res.guns || []
        this.gunCount = res.gunCount || this.guns.length
        this.deviceMode = true
        this.gunNo = 0
        this.stage = 'select'
        const usable = this.guns.filter((g) => g.stage === 'plugged').length
        if (usable > 0) {
          this.setAlert('有 ' + usable + ' 把枪已插好，选择后即可启动充电', '')
        } else {
          this.setAlert('请插枪后再启动；下方为各枪当前状态', 'warn')
        }
      } catch (e) {
        if (e.message === 'network') {
          this.setAlert('网络异常，请检查连接后重试', 'danger')
        } else if (e.message !== 'auth') {
          this.setAlert('二维码无效或已过期，请重新扫码', 'danger')
          this.stage = 'invalid'
          this.deviceMode = false
        }
      } finally {
        this.busy = false
      }
    },

    selectGun(g) {
      this.gunNo = g.gunNo
      this.deviceMode = false
      this.setAlert('', '')
      this.loadConnector()
    },

    backToGuns() {
      this.deviceMode = true
      this.stage = 'select'
      this.setAlert('请选择要使用的充电枪', '')
    },

    // 有效金额：10-500 元。输入过程中实时判定，避免出现「选了但没选中」的中间态。
    validAmount(value) {
      return !isNaN(value) && value >= 10 && value <= 500
    },

    chooseAmount(value) {
      this.amount = value
      this.lastPresetAmount = value
      this.customOpen = false
      this.customFocus = false
      this.setAlert('', '')
    },

    toggleCustom() {
      if (this.customOpen) {
        this.customOpen = false
        this.customFocus = false
        // 收起时若输入非法，退回上一个预设金额，页面上不会出现「没有任何选中金额」。
        if (this.amount === 'custom' && !this.validAmount(Number(this.customAmount))) {
          this.amount = this.lastPresetAmount
        }
        return
      }
      this.customOpen = true
      this.customFocus = true
      // 只有「自定义」正被选中时才回填数值供继续微调；否则清空，
      // 免得磁贴显示旧数字、实际选中的却是预设金额。
      if (!(this.amount === 'custom' && this.validAmount(Number(this.customAmount)))) {
        this.customAmount = ''
      }
    },

    // 输入即选中：只要落在 10-500 区间就立刻成为当前金额，不再需要「确定」二次确认。
    // 输入非法时立刻退回预设金额，避免出现「磁贴高亮但金额无效」的假选中。
    onCustomInput(e) {
      const raw = e && e.detail ? e.detail.value : this.customAmount
      this.customAmount = raw === undefined || raw === null ? '' : String(raw)
      if (this.validAmount(Number(this.customAmount))) {
        this.amount = 'custom'
        this.setAlert('', '')
        return
      }
      if (this.amount === 'custom') this.amount = this.lastPresetAmount
    },

    // 失焦只做校验与落定，不收起输入框——收起交给磁贴或选择预设，
    // 否则「点磁贴收起」会先触发 blur 再触发 click，把面板又顶开。
    onCustomBlur() {
      this.customFocus = false
      const raw = String(this.customAmount || '')
      if (!raw) {
        this.amount = this.lastPresetAmount
        return
      }
      if (!this.validAmount(Number(raw))) {
        this.amount = this.lastPresetAmount
        this.setAlert('请输入 10 至 500 之间的金额', 'danger')
        return
      }
      this.amount = 'custom'
    },

    // 展开/收起充值面板。面板与插枪流程解耦：充电中、未插枪都能充值，
    // 只是「确认充值」主按钮仍然只在插枪占位阶段出现。
    // 保留当前提示：枪故障/离线这类警告不能因为点开充值就消失。
    toggleRecharge() {
      this.rechargeOpen = !this.rechargeOpen
    },

    // 支付发起前记下当前阶段，失败或到账后回位：充电中不能被改成待启动。
    beginPayStage() {
      this.prevStage = this.stage
      if (this.stage !== 'charging') this.stage = 'paying'
    },

    // 支付结束（成功/失败/取消）后恢复阶段。只有从「已插枪」发起的充值
    // 才推进到 ready（可启动），其余原样回到充值前的状态。
    restoreStage() {
      if (this.prevStage === 'charging') {
        this.stage = 'charging'
        return
      }
      if (this.prevStage === 'plugged') {
        this.stage = 'ready'
        return
      }
      this.stage = this.prevStage && this.prevStage !== 'paying' ? this.prevStage : 'plugged'
    },

    restoreStageOnFail() {
      this.stage = this.prevStage === 'charging' ? 'charging' : 'plugged'
    },

    async doRecharge() {
      const value = this.amount === 'custom' ? Number(this.customAmount) : this.amount
      if (!this.validAmount(value)) {
        this.setAlert('请选择 10 至 500 之间的充值金额', 'danger')
        return
      }
      this.customOpen = false
      this.customFocus = false
      this.busy = true
      this.setAlert('正在调起微信支付', '')
      try {
        this.order = await this.request('/api/c/recharge', 'POST', { amount: String(value) })
        this.beginPayStage()
        if (this.order.payMode === 'jsapi' && this.order.jsapi) {
          // #ifdef H5
          try {
            await this.invokeWeChatPay(this.order.jsapi)
          } catch (e) {
            this.restoreStageOnFail()
            if (e.message === 'cancel') {
              this.setAlert('已取消支付', 'warn')
            } else if (e.message === 'no_bridge') {
              this.setAlert('请在微信内打开才能完成支付', 'danger')
            } else {
              this.setAlert('支付未完成，请重新选择金额充值', 'danger')
            }
            return
          }
          // #endif
          this.setAlert('支付已提交，正在确认到账', '')
          this.pollRecharge(this.order.orderId)
        }
      } catch (e) {
        this.restoreStageOnFail()
        this.setAlert('支付未完成，请重新选择金额充值', 'danger')
      } finally {
        this.busy = false
      }
    },

    // #ifdef H5
    // invokeWeChatPay opens the native payment panel inside WeChat. Resolution
    // only means the user finished the panel; money is confirmed server-side.
    invokeWeChatPay(params) {
      return new Promise((resolve, reject) => {
        const run = () => {
          if (typeof WeixinJSBridge === 'undefined') {
            reject(new Error('no_bridge'))
            return
          }
          WeixinJSBridge.invoke('getBrandWCPayRequest', params, (res) => {
            const msg = (res && res.err_msg) || ''
            if (msg === 'get_brand_wcpay_request:ok') {
              resolve()
            } else if (msg === 'get_brand_wcpay_request:cancel') {
              reject(new Error('cancel'))
            } else {
              reject(new Error('pay_failed'))
            }
          })
        }
        if (typeof WeixinJSBridge === 'undefined') {
          if (typeof document !== 'undefined' && document.addEventListener) {
            document.addEventListener('WeixinJSBridgeReady', run, false)
            return
          }
          reject(new Error('no_bridge'))
          return
        }
        run()
      })
    },
    // #endif

    // 到账后的统一收尾：刷新余额、回到充值前的阶段，并区分「充电中续充」
    // 与「插枪前充值」两种文案——前者服务端已把新余额下发到桩。
    async afterPaid() {
      await this.loadSettings()
      this.restoreStage()
      // 收起面板，把主按钮还给当前阶段（充电中=刷新枪状态，插件后=开始充电）。
      this.rechargeOpen = false
      if (this.prevStage === 'charging') {
        this.setAlert('充值到账，新余额已下发到充电桩，可继续充电', '')
      } else {
        this.setAlert('充值到账，余额充足', '')
      }
    },

    // pollRecharge waits for the server to confirm the payment. The page never
    // credits the wallet itself: 到账只由服务端回调或主动查单决定。
    async pollRecharge(orderId) {
      this.pollToken = (this.pollToken || 0) + 1
      const token = this.pollToken
      for (let i = 0; i < 20; i++) {
        await new Promise((r) => setTimeout(r, 1500))
        if (token !== this.pollToken) return
        try {
          const res = await this.request(
            '/api/c/recharge/status?orderId=' + encodeURIComponent(orderId), 'GET')
          if (res.status === 'paid') {
            await this.afterPaid()
            return
          }
        } catch (e) {
          // 轮询期间的网络抖动直接重试，不打断用户
        }
      }
      if (token !== this.pollToken) return
      await this.loadSettings()
      this.restoreStageOnFail()
      this.rechargeOpen = true
      this.setAlert('支付结果确认中，稍后余额会自动更新', 'warn')
    },

    async confirmPayment() {
      if (!this.order) {
        this.restoreStageOnFail()
        this.setAlert('支付未完成，请重新选择金额充值', 'danger')
        return
      }
      this.busy = true
      try {
        // dev 模式没有真实商户，只能靠 payToken 模拟到账；真实支付一律以
        // 服务端回调/主动查单为准，页面绝不自行加余额。
        if (this.order.payMode === 'dev') {
          await this.request('/api/c/recharge/notify', 'POST', {
            orderId: this.order.orderId, payToken: this.order.payToken
          })
          await this.afterPaid()
          return
        }
        const res = await this.request(
          '/api/c/recharge/status?orderId=' + encodeURIComponent(this.order.orderId), 'GET')
        if (res.status === 'paid') {
          await this.afterPaid()
        } else {
          this.setAlert('支付尚未到账，请稍候再试', 'warn')
        }
      } catch (e) {
        this.setAlert('支付结果确认中，请勿重复支付', 'warn')
      } finally {
        this.busy = false
      }
    },

    async doStart() {
      this.busy = true
      this.setAlert('下发启动指令中', '')
      try {
        await this.request('/api/c/charge/start', 'POST', {
          deviceId: this.deviceId, gunNo: this.gunNo
        })
        this.stage = 'starting'
        // 联调期：真实 0x34 应答到达后由 SSE/轮询切到 charging；
        // 这里保留设计稿约定的「模拟启动成功」按钮，不自动跳过。
      } catch (e) {
        switch (e.code) {
          case 'insufficient':
            // 并发扣款或余额被清空：刷新余额，让金额选择区立即回来。
            this.loadSettings()
            this.setAlert('余额不足，请先充值金额后再启动', 'warn')
            this.stage = 'plugged'
            break
          case 'busy':
            this.setAlert('该枪正在被其他操作占用，请稍后重试', 'warn')
            break
          case 'balance_on_pile':
            // 账户余额已下发给另一把正在充电的枪：钱不是没了，是被占用。
            // 刷新余额和枪状态，等那笔结算后再启动。
            this.loadSettings()
            this.setAlert('上一笔充电尚未结束，余额已下发到充电桩，请等它结束并结算后再启动', 'warn')
            break
          case 'unplug':
            this.setAlert('请插入充电枪。枪插入后状态变为占位，才能开始充电', 'warn')
            this.stage = 'unplug'
            break
          case 'offline':
            this.setAlert('设备当前离线，请稍后再试', 'danger')
            this.stage = 'invalid'
            break
          case 'fault':
            this.setAlert('该充电枪故障，请选择其他枪', 'danger')
            this.stage = 'invalid'
            break
          case 'charging':
            this.setAlert('该枪正在充电中', '')
            this.stage = 'charging'
            break
          case 'unauthorized':
            this.stage = 'auth'
            break
          default:
            this.setAlert(e.message || '启动失败，请确认枪已插好并重试', 'danger')
        }
      } finally {
        this.busy = false
      }
    },

    async onPrimary() {
      // 按钮已置灰，这里只兜底：横幅已说明原因，不再叠一条重复提示。
      if (this.accountDisabled) return
      // 手动展开的充值面板优先：充电中/未插枪时主按钮就是「确认充值」。
      if (this.rechargeFlow) return this.doRecharge()
      switch (this.stage) {
        case 'auth': return this.doAuth()
        case 'unplug': return this.loadConnector()
        case 'offline': return this.loadConnector()
        case 'plugged': return this.hasBalance ? this.doStart() : this.doRecharge()
        case 'paying': return this.confirmPayment()
        case 'ready': return this.doStart()
        case 'starting':
          this.stage = 'charging'
          this.setAlert('已进入充电状态（模拟）', '')
          return
        case 'charging': return this.loadConnector()
        case 'invalid': return this.rescan()
      }
    },

    onCardStart() {
      if (this.accountDisabled) return
      if (!this.cardStartEnabled) {
        this.setAlert('请先在设置中启用刷卡启动充电', 'warn')
        this.settingsOpen = true
        return
      }
      this.setAlert('请刷卡或 NFC 贴近读卡区', '')
    },

    async onSwitch(e) {
      const enabled = !!e.detail.value
      try {
        const res = await this.request('/api/c/user/settings', 'PUT', {
          cardStartEnabled: enabled
        })
        this.cardStartEnabled = !!res.cardStartEnabled
      } catch (err) {
        if (err.code === 'user_disabled') {
          // 服务端拒绝时把开关拨回去，否则界面会显示一个并未生效的状态。
          this.cardStartEnabled = !enabled
          this.setAlert('账号已被禁用，无法修改设置', 'danger')
          return
        }
        this.setAlert('设置保存失败，请重试', 'danger')
      }
    },

    copyCard() {
      if (!this.cardNo) return
      uni.setClipboardData({ data: this.cardNo, success: () => {
        uni.showToast({ title: '卡号已复制', icon: 'success' })
      } })
    },

    /* ---------- 提现：金额一律整数分运算，页面不做浮点金额计算 ---------- */
    // "12.34" -> 1234；非法输入返回 -1。仅用于范围校验，不参与任何账务相加。
    yuanToCents(raw) {
      const s = String(raw == null ? '' : raw).trim()
      if (!/^\d+(\.\d{1,2})?$/.test(s)) return -1
      const parts = s.split('.')
      const frac = ((parts[1] || '') + '00').slice(0, 2)
      return Number(parts[0]) * 100 + Number(frac)
    },

    async loadWithdrawCfg() {
      if (!this.token) return
      try {
        this.withdrawCfg = await this.request('/api/c/withdraw/config', 'GET')
      } catch (e) {
        // 401 已由 request() 处理；其余失败保留旧值，不影响主流程
      }
    },

    async loadWithdrawRecords() {
      if (!this.token) return
      try {
        const res = await this.request('/api/c/withdraw/list?limit=20', 'GET')
        this.withdrawRecords = res.data || []
      } catch (e) {
        this.withdrawRecords = []
      }
    },

    toggleWithdraw() {
      this.withdrawOpen = !this.withdrawOpen
      if (!this.withdrawOpen) return
      this.withdrawMsg = ''
      this.withdrawAmount = ''
      this.loadWithdrawCfg()
      this.loadWithdrawRecords()
    },

    fillAllWithdraw() {
      // 用服务端下发的展示串回填，避免前端把浮点数再转一次。
      if (this.withdrawCfg) this.withdrawAmount = this.withdrawCfg.availableYuan
    },

    onWithdrawInput(e) {
      const raw = e && e.detail ? e.detail.value : this.withdrawAmount
      this.withdrawAmount = raw === undefined || raw === null ? '' : String(raw)
      this.withdrawMsg = ''
    },

    async submitWithdraw() {
      if (!this.canSubmitWithdraw) return
      this.withdrawBusy = true
      this.withdrawMsg = ''
      try {
        const res = await this.request('/api/c/withdraw', 'POST', {
          amount: String(this.withdrawAmount).trim()
        })
        this.withdrawMsg = res.needReview
          ? '已提交 ¥' + res.order.amountYuan + '，等待运营审核'
          : '已提交 ¥' + res.order.amountYuan + '，退款处理中'
        this.withdrawAmount = ''
        await this.loadWithdrawCfg()
        await this.loadWithdrawRecords()
      } catch (e) {
        this.withdrawMsg = e.message || '提交失败，请稍后重试'
      } finally {
        this.withdrawBusy = false
      }
    },

    async cancelWithdraw(id) {
      try {
        await this.request('/api/c/withdraw/' + encodeURIComponent(id) + '/cancel', 'POST')
        this.withdrawMsg = '已撤销，金额回到可提现余额'
        await this.loadWithdrawCfg()
        await this.loadWithdrawRecords()
      } catch (e) {
        this.withdrawMsg = e.message || '撤销失败，请稍后重试'
      }
    },

    shortTime(t) {
      if (!t) return ''
      const d = new Date(t)
      if (isNaN(d.getTime())) return ''
      const p = (n) => String(n).padStart(2, '0')
      return p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' + p(d.getHours()) + ':' + p(d.getMinutes())
    },

    withdrawBadge(status) {
      return {
        pending_review: 'badge-warn', approved: 'badge-info', refunding: 'badge-info',
        succeeded: 'badge-ok', failed: 'badge-danger', rejected: 'badge-danger',
        canceled: 'badge-info'
      }[status] || 'badge-info'
    },

    rescan() {
      uni.scanCode({
        success: (res) => {
          try {
            const query = res.result.split('?')[1] || ''
            const params = {}
            query.split('&').forEach((pair) => {
              const kv = pair.split('=')
              if (kv[0]) params[decodeURIComponent(kv[0])] = decodeURIComponent(kv[1] || '')
            })
            this.deviceId = params.deviceId || this.deviceId
            this.gunNo = params.gunNo ? Number(params.gunNo) : 0
            this.tenantId = params.tenantId || this.tenantId
            this.stage = this.token ? (this.gunNo > 0 ? 'unplug' : 'select') : 'auth'
            this.setAlert('', '')
            if (this.gunNo > 0) {
              this.deviceMode = false
              this.loadConnector()
            } else {
              this.loadDevice()
            }
          } catch (e) {
            this.setAlert('二维码无效或已过期，请重新扫码', 'danger')
          }
        }
      })
    }
  }
}
</script>

<style scoped>
.page { max-width: 480px; margin: 0 auto; padding: 16px; box-sizing: border-box; }
.card { background: #fff; border: 1px solid #e5eaf2; border-radius: 12px; padding: 16px; margin-bottom: 12px; }
.gun-head { display: flex; align-items: center; justify-content: space-between; }
.gun-title { font-size: 17px; font-weight: 500; color: #1f2937; }
.gun-meta { display: flex; justify-content: space-between; margin-top: 12px; font-size: 12px; color: #6b7280; }
.badge { font-size: 12px; padding: 4px 10px; border-radius: 999px; }
.badge-ok { color: #0f7b4f; background: #e7f7ef; }
.badge-warn { color: #9a6700; background: #fff5d6; }
.badge-info { color: #1d4ed8; background: #e8efff; }
.badge-danger { color: #b42318; background: #fee9e7; }
.gun-row { padding: 12px 0; border-bottom: 1px solid #f0f2f6; }
.gun-row:last-child { padding-bottom: 0; border-bottom: none; }
.gun-row-head { display: flex; align-items: center; justify-content: space-between; }
.gun-row-title { font-size: 15px; font-weight: 500; color: #1f2937; }
.gun-row-meta { display: flex; align-items: center; justify-content: space-between; margin-top: 6px; }
.gun-row-note { font-size: 12px; color: #6b7280; }
.switch-link { display: block; margin-top: 10px; font-size: 12px; color: #3b82f6; }
.alert { border-radius: 8px; padding: 12px 14px; margin-bottom: 12px; font-size: 13px; line-height: 1.5; }
.alert.warn { color: #8a5a00; background: #fff6de; border: 1px solid #f5dfa0; }
.alert.danger { color: #a8271b; background: #fdecea; border: 1px solid #f3c6c0; }
/* 禁用横幅：比普通提示更重，进页面第一屏就要看见。 */
.banned-card { border-color: #f3c6c0; background: #fff7f6; }
.banned-head { display: flex; align-items: center; justify-content: space-between; }
.banned-title { font-size: 16px; font-weight: 600; color: #a8271b; }
.banned-note { display: block; margin-top: 8px; font-size: 12px; line-height: 1.6; color: #7a3a33; }
.banned-reason { display: block; margin-top: 6px; font-size: 12px; color: #a8271b; }
.section-title { font-size: 14px; font-weight: 500; color: #374151; margin-bottom: 12px; }
/* 钱包卡：余额是页面上最先要被看见的信息，字号明显大于普通行。 */
.wallet-card { padding: 16px; }
.wallet-head { display: flex; align-items: center; justify-content: space-between; }
.wallet-label { font-size: 13px; color: #6b7280; }
.wallet-body { display: flex; align-items: center; justify-content: space-between; margin-top: 8px; }
.wallet-amount { font-size: 28px; font-weight: 600; color: #111827; letter-spacing: 0.5px; }
.btn-recharge {
  margin: 0; padding: 0 18px; height: 34px; line-height: 34px;
  font-size: 13px; color: #fff; background: #3b82f6; border-radius: 999px;
}
.btn-recharge::after { border: none; }
.wallet-note { display: block; margin-top: 10px; font-size: 12px; color: #9ca3af; line-height: 1.5; }
.section-head { display: flex; align-items: center; justify-content: space-between; margin-bottom: 12px; }
.section-head .section-title { margin-bottom: 0; }
.close-link { font-size: 12px; color: #6b7280; }
.amount-grid { display: grid; grid-template-columns: repeat(3, 1fr); gap: 10px; }
.amount { text-align: center; padding: 12px 0; border: 1px solid #d9e0ea; border-radius: 8px; font-size: 15px; color: #374151; }
.amount.active { border-color: #3b82f6; color: #1d4ed8; background: #eef4ff; }
/* 自定义磁贴展开时给一点边框反馈，但不抢走「已选中」的高亮语义。 */
.amount.custom.open { border-color: #a9c6ff; border-style: dashed; }
.custom-row { display: flex; align-items: center; gap: 10px; margin-top: 12px; }
.currency { font-size: 15px; color: #6b7280; }
.custom-input { flex: 1; border: 1px solid #d9e0ea; border-radius: 8px; padding: 8px 10px; font-size: 14px; }
.custom-tip { font-size: 12px; color: #9ca3af; white-space: nowrap; }
/* 电价卡：当前时段单价是首屏核心信息，总价字号大于分项，分项只作解释 */
.price-card { padding: 16px 16px 8px; }
.price-head { display: flex; align-items: center; justify-content: space-between; }
.price-head .section-title { margin-bottom: 0; }
.price-zone { font-size: 11px; color: #9ca3af; }
.price-now { margin-top: 12px; padding: 14px; border-radius: 10px; background: linear-gradient(135deg, #eef4ff, #f7faff); border: 1px solid #dbe7ff; }
.price-now-head { display: flex; align-items: center; justify-content: space-between; }
.price-now-main { display: flex; align-items: baseline; margin-top: 10px; color: #1d4ed8; }
.price-currency { font-size: 16px; font-weight: 600; }
.price-value { font-size: 32px; font-weight: 700; letter-spacing: 0.5px; }
.price-per { margin-left: 4px; font-size: 12px; color: #6b7280; }
.price-split { display: flex; align-items: center; gap: 8px; margin-top: 6px; }
.split-item { font-size: 12px; color: #374151; }
.split-dot { font-size: 12px; color: #c0c6d0; }
.price-note { display: block; margin-top: 8px; font-size: 11px; color: #9ca3af; line-height: 1.5; }
/* 尖/峰/平/谷沿用行业配色：尖峰偏红、平段蓝、谷段绿 */
.period { font-size: 11px; padding: 2px 7px; border-radius: 999px; }
.period-sharp { color: #b42318; background: #fee9e7; }
.period-peak { color: #9a6700; background: #fff5d6; }
.period-flat { color: #1d4ed8; background: #e8efff; }
.period-valley { color: #0f7b4f; background: #e7f7ef; }
.price-list { margin-top: 12px; }
.price-list-head { display: flex; align-items: center; justify-content: space-between; padding: 4px 0 8px; }
.price-row { display: flex; align-items: center; gap: 10px; padding: 9px 0; border-top: 1px solid #f0f2f6; }
.price-row-time { font-size: 13px; color: #374151; }
.price-row-right { margin-left: auto; text-align: right; }
.price-row-total { display: block; font-size: 14px; font-weight: 500; color: #111827; }
.price-row-sub { display: block; margin-top: 2px; font-size: 10px; color: #9ca3af; }
/* 底部单价条：与参考图一致，按启动前的最后一眼总价 */
.price-strip { display: flex; align-items: baseline; justify-content: space-between; padding-bottom: 10px; border-bottom: 1px solid #f0f2f6; }
.strip-main { display: flex; align-items: baseline; color: #1d4ed8; }
.strip-value { font-size: 22px; font-weight: 700; }
.strip-sub { font-size: 11px; color: #9ca3af; }
.action-card { display: flex; flex-direction: column; gap: 10px; }
.btn-primary { background: #3b82f6; color: #fff; border-radius: 8px; font-size: 15px; height: 44px; line-height: 44px; }
.btn-secondary { background: #fff; color: #3b82f6; border: 1px solid #a9c6ff; border-radius: 8px; font-size: 14px; height: 40px; line-height: 40px; }
/* 禁用账号：按钮置灰，避免用户反复点击后只得到「已禁用」这种重复反馈。 */
.btn-disabled { background: #e5e7eb !important; color: #9ca3af !important; border-color: #e5e7eb !important; }
.hint { font-size: 12px; color: #6b7280; text-align: center; }
.user-row { display: flex; align-items: center; gap: 10px; padding: 4px 0 12px; border-bottom: 1px solid #f0f2f6; }
.avatar { width: 44px; height: 44px; border-radius: 50%; flex-shrink: 0; background: #e5e7eb; }
.avatar-phantom { display: flex; align-items: center; justify-content: center; font-size: 20px; color: #fff; background: linear-gradient(135deg, #3b82f6, #2563eb); }
.nickname { font-size: 16px; font-weight: 600; color: #111827; flex: 1; }
.user-tag { font-size: 11px; color: #2563eb; background: #eff6ff; border-radius: 10px; padding: 3px 8px; }
.row { display: flex; align-items: center; justify-content: space-between; padding: 10px 0; border-bottom: 1px solid #f0f2f6; }
.row:last-child { border-bottom: none; }
.row-label { display: block; font-size: 13px; color: #374151; }
.card-no { display: block; margin-top: 4px; font-size: 15px; color: #111827; letter-spacing: 1px; }
.copy { font-size: 13px; color: #3b82f6; }
.chevron { font-size: 12px; color: #6b7280; }
.setting-row { display: flex; align-items: center; justify-content: space-between; padding-top: 12px; }
.setting-note { display: block; margin-top: 4px; font-size: 11px; color: #9ca3af; }
</style>
