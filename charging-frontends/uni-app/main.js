import App from './App.vue'
import { createSSRApp } from 'vue'

// HBuilderX (Vue 3) entry. createSSRApp is what uni-app expects for H5/MP.
export function createApp() {
  const app = createSSRApp(App)
  return { app }
}
