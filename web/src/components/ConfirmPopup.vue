<template>
  <van-popup :show="show" teleport="body" round class="host-popup confirm-popup" aria-modal="true"
    :aria-labelledby="titleId"
    @update:show="val => { if (!val) emit('cancel') }"
    @opened="cancelBtn?.$el?.focus()" @closed="restoreFocus"
    @keydown.tab="trapFocus" @keydown.esc.prevent="emit('cancel')">
    <h3 :id="titleId">{{ title }}</h3>
    <p v-if="message" class="confirm-message">{{ message }}</p>
    <label v-if="checkboxLabel" class="confirm-checkbox">
      <input type="checkbox" :checked="checked" @change="emit('update:checked', $event.target.checked)" />
      <span>{{ checkboxLabel }}</span>
    </label>
    <div class="host-actions">
      <van-button ref="cancelBtn" size="small" plain :disabled="loading" @click="emit('cancel')">
        {{ cancelText || t('common.cancel') }}
      </van-button>
      <van-button size="small" :type="danger ? 'danger' : 'primary'" :loading="loading" @click="emit('confirm')">
        {{ confirmText || t('common.confirm') }}
      </van-button>
    </div>
  </van-popup>
</template>

<script setup>
import { ref, useId } from 'vue'
import { usePopupFocus } from '../composables/usePopupFocus'
import { t } from '../i18n/index.js'

const props = defineProps({
  show: Boolean,
  title: { type: String, default: '' },
  message: { type: String, default: '' },
  confirmText: { type: String, default: '' },
  cancelText: { type: String, default: '' },
  danger: Boolean,
  loading: Boolean,
  checkboxLabel: { type: String, default: '' },
  checked: Boolean,
})
const emit = defineEmits(['confirm', 'cancel', 'update:checked'])
const titleId = useId()
const cancelBtn = ref(null)
const { restoreFocus, trapFocus } = usePopupFocus(() => props.show)
</script>
