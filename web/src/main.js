import { createApp } from 'vue'
import { autoAnimatePlugin } from '@formkit/auto-animate/vue'
import { VueQueryPlugin } from '@tanstack/vue-query'
import {
  Button, Field, CellGroup, Cell, Switch, Popup, Progress, Tag, Empty,
  Tabs, Tab, RadioGroup, Radio, CheckboxGroup, Checkbox, Loading, Icon,
  Divider, NavBar, Collapse, CollapseItem, Popover, Pagination,
} from 'vant'
import 'vant/lib/index.css'
import './style.css'
import App from './App.vue'

document.documentElement.classList.add('van-theme-dark')

const app = createApp(App)
app.use(autoAnimatePlugin, { duration: 180 })
app.use(VueQueryPlugin, {
  queryClientConfig: {
    defaultOptions: {
      queries: { retry: 0, refetchOnWindowFocus: false },
      mutations: { retry: 0 },
    },
  },
})
for (const c of [Button, Field, CellGroup, Cell, Switch, Popup, Progress, Tag, Empty,
  Tabs, Tab, RadioGroup, Radio, CheckboxGroup, Checkbox, Loading, Icon, Divider, NavBar, Collapse, CollapseItem, Popover, Pagination]) {
  app.use(c)
}
app.mount('#app')
