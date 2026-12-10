<template>
  <view class="page">
    <view class="card gun-card">
      <view class="gun-head">
        <text class="gun-title">{{ gun.stationName || '充电场站' }}</text>
        <text :class="['badge', badgeClass]">{{ statusText }}</text>
      </view>
      <view class="gun-meta">
        <text>设备 {{ gun.deviceId || '—' }}</text>
        <text>枪号 {{ gun.gunNo || '—' }}</text>
      </view>
    </view>

    <view v-if="alert" :class="['alert', alert.level]">{{ alert.text }}</view>

    <view v-if="stage === 'plugged' || stage === 'paying'" class="card">
      <view class="section-title">选择充值金额</view>
      <view class="amount-grid">
        <view
          v-for="item in amounts"
          :key="item"
          :class="['amount', { active: amount === item }]"
          @click="chooseAmount(item)"
        >¥{{ item }}</view>
        <view :class="['amount', 'custom', { active: customOpen }]" @click="customOpen = !customOpen">
          {{ customOpen ? '收起' : '自定义' }}
        </view>
      </view>
      <view v-if="customOpen" class="custom-row">
        <text class="currency">¥</text>
        <input
          class="custom-input"
          type="digit"
          v-model="customAmount"
          placeholder="10 - 500"
          maxlength="6"
        />
        <text :class="['amount', 'tiny', { active: amount === 'custom' }]" @click="chooseCustom">确定</text>
      </view>
      <view class="balance-line">当前余额 ¥{{ balanceYuan }}</view>
    </view>

    <view class="card action-card">
      <button class="btn-primary" :loading="busy" @click="onPrimary">{{ primaryLabel }}</button>
      <button class="btn-secondary" @click="onCardStart">刷卡充电</button>
      <text v-if="cardHint" class="hint">{{ cardHint }}</text>
    </view>

    <view class="card account-card">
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
      gunNo: 1,
      gun: { deviceId: '', gunNo: 0, stationName: '', status: '', plugged: false },
      stage: 'auth',
      alert: null,
      busy: false,
      amounts: [10, 20, 50, 100],
      amount: 20,
      customOpen: false,
      customAmount: '',
      balanceYuan: '0.00',
      token: '',
      cardNo: '',
      cardStartEnabled: false,
      settingsOpen: false,
      order: null
    }
  },

  computed: {
    primaryLabel() {
      return {
        auth: '微信授权',
        unplug: '刷新枪状态',
        plugged: '确认充值',
        paying: '模拟支付完成',
        ready: '开始充电',
        starting: '模拟启动成功',
        charging: '刷新枪状态',
        invalid: '重新扫码'
      }[this.stage] || '刷新枪状态'
    },
    statusText() {
      return {
        auth: '待授权', unplug: '未插枪', plugged: '占位（已插枪）',
        paying: '充值中', ready: '待启动', starting: '启动中',
        charging: '充电中', invalid: '不可用'
      }[this.stage] || '未知'
    },
    badgeClass() {
      return {
        auth: 'badge-warn', unplug: 'badge-warn', plugged: 'badge-ok',
        paying: 'badge-info', ready: 'badge-info', starting: 'badge-info',
        charging: 'badge-ok', invalid: 'badge-danger'
      }[this.stage] || 'badge-info'
    },
    cardHint() {
      return this.cardStartEnabled ? '刷卡模式：请刷卡或 NFC 贴近读卡区' : ''
    }
  },

  onLoad(options) {
    this.tenantId = options.tenantId || this.tenantId
    this.deviceId = options.deviceId || ''
    this.gunNo = Number(options.gunNo || 1)
    this.token = uni.getStorageSync('oc_c_token') || ''
    if (!this.deviceId) {
      this.stage = 'invalid'
      this.setAlert('二维码无效或已过期，请重新扫码', 'danger')
      return
    }
    if (this.token) {
      this.loadSettings()
      this.loadConnector()
    }
  },

  methods: {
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
              reject(err)
              return
            }
            resolve(res.data)
          },
          fail: () => reject(new Error('network'))
        })
      })
    },

    async doAuth() {
      this.busy = true
      this.setAlert('', '')
      try {
        let code = ''
        // #ifdef MP-WEIXIN
        const login = await new Promise((resolve, reject) => {
          uni.login({ provider: 'weixin', success: resolve, fail: reject })
        })
        code = login.code
        // #endif
        // #ifndef MP-WEIXIN
        code = uni.getStorageSync('oc_dev_wechat_code') || ('dev-' + Date.now())
        // #endif
        const res = await this.request('/api/c/auth/wechat', 'POST', {
          code, tenantId: this.tenantId
        })
        this.token = res.token
        this.cardNo = res.cardNo
        uni.setStorageSync('oc_c_token', this.token)
        await this.loadSettings()
        await this.loadConnector()
      } catch (e) {
        if (e.message !== 'auth') {
          this.setAlert('需要微信授权后才能充电，请重新授权', 'warn')
        }
      } finally {
        this.busy = false
      }
    },

    async loadSettings() {
      try {
        const res = await this.request('/api/c/user/settings', 'GET')
        this.cardNo = res.cardNo
        this.cardStartEnabled = !!res.cardStartEnabled
        this.balanceYuan = res.balanceYuan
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
          this.setAlert('枪已插好，请选择金额', '')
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

    chooseAmount(value) {
      this.amount = value
      this.customOpen = false
    },

    chooseCustom() {
      const value = Number(this.customAmount)
      if (!this.customAmount || isNaN(value) || value < 10 || value > 500) {
        this.setAlert('请输入 10 至 500 之间的金额', 'danger')
        return
      }
      this.amount = 'custom'
      this.customOpen = false
      this.setAlert('', '')
    },

    async doRecharge() {
      const value = this.amount === 'custom' ? Number(this.customAmount) : this.amount
      if (!value || value < 10 || value > 500) {
        this.setAlert('请选择 10 至 500 之间的充值金额', 'danger')
        return
      }
      this.busy = true
      this.setAlert('正在调起微信支付', '')
      try {
        this.order = await this.request('/api/c/recharge', 'POST', { amount: String(value) })
        this.stage = 'paying'
      } catch (e) {
        this.setAlert('支付未完成，请重新选择金额充值', 'danger')
      } finally {
        this.busy = false
      }
    },

    async confirmPayment() {
      if (!this.order) {
        this.stage = 'plugged'
        this.setAlert('支付未完成，请重新选择金额充值', 'danger')
        return
      }
      this.busy = true
      try {
        await this.request('/api/c/recharge/notify', 'POST', {
          orderId: this.order.orderId, payToken: this.order.payToken
        })
        await this.loadSettings()
        this.stage = 'ready'
        this.setAlert('充值到账，余额充足', '')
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
            this.setAlert('余额不足，请先充值或调整金额', 'warn')
            this.stage = 'plugged'
            break
          case 'busy':
            this.setAlert('该枪正在被其他操作占用，请稍后重试', 'warn')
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
      switch (this.stage) {
        case 'auth': return this.doAuth()
        case 'unplug': return this.loadConnector()
        case 'plugged': return this.doRecharge()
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
        this.setAlert('设置保存失败，请重试', 'danger')
      }
    },

    copyCard() {
      if (!this.cardNo) return
      uni.setClipboardData({ data: this.cardNo, success: () => {
        uni.showToast({ title: '卡号已复制', icon: 'success' })
      } })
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
            this.gunNo = Number(params.gunNo || this.gunNo)
            this.tenantId = params.tenantId || this.tenantId
            this.stage = this.token ? 'unplug' : 'auth'
            this.setAlert('', '')
            this.loadConnector()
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
.alert { border-radius: 8px; padding: 12px 14px; margin-bottom: 12px; font-size: 13px; line-height: 1.5; }
.alert.warn { color: #8a5a00; background: #fff6de; border: 1px solid #f5dfa0; }
.alert.danger { color: #a8271b; background: #fdecea; border: 1px solid #f3c6c0; }
.section-title { font-size: 14px; font-weight: 500; color: #374151; margin-bottom: 12px; }
.amount-grid { display: grid; grid-template-columns: repeat(3, 1fr); gap: 10px; }
.amount { text-align: center; padding: 12px 0; border: 1px solid #d9e0ea; border-radius: 8px; font-size: 15px; color: #374151; }
.amount.active { border-color: #3b82f6; color: #1d4ed8; background: #eef4ff; }
.amount.tiny { padding: 8px 12px; font-size: 13px; }
.custom-row { display: flex; align-items: center; gap: 10px; margin-top: 12px; }
.currency { font-size: 15px; color: #6b7280; }
.custom-input { flex: 1; border: 1px solid #d9e0ea; border-radius: 8px; padding: 8px 10px; font-size: 14px; }
.balance-line { margin-top: 14px; font-size: 12px; color: #6b7280; }
.action-card { display: flex; flex-direction: column; gap: 10px; }
.btn-primary { background: #3b82f6; color: #fff; border-radius: 8px; font-size: 15px; height: 44px; line-height: 44px; }
.btn-secondary { background: #fff; color: #3b82f6; border: 1px solid #a9c6ff; border-radius: 8px; font-size: 14px; height: 40px; line-height: 40px; }
.hint { font-size: 12px; color: #6b7280; text-align: center; }
.row { display: flex; align-items: center; justify-content: space-between; padding: 10px 0; border-bottom: 1px solid #f0f2f6; }
.row:last-child { border-bottom: none; }
.row-label { display: block; font-size: 13px; color: #374151; }
.card-no { display: block; margin-top: 4px; font-size: 15px; color: #111827; letter-spacing: 1px; }
.copy { font-size: 13px; color: #3b82f6; }
.chevron { font-size: 12px; color: #6b7280; }
.setting-row { display: flex; align-items: center; justify-content: space-between; padding-top: 12px; }
.setting-note { display: block; margin-top: 4px; font-size: 11px; color: #9ca3af; }
</style>
