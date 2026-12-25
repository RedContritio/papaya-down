<template>
  <article class="video-card">
    <button type="button" class="card" @click.capture="onClick" @click="emit('detail', media)"
      @pointerenter="onPointerEnter" @pointerleave="onPointerLeave" @pointerdown="onPointerDown"
      @pointermove="onPointerMove" @pointerup="onPointerUp" @pointercancel="onPointerCancel">
      <span class="cover">
        <img v-if="media.cover" :key="media.cover" :src="coverUrl(media)" alt="" loading="lazy" decoding="async" @error="hideImg" />
        <video v-if="isPreviewActive && previewSrc && !previewFailed" class="card-preview"
          :class="{ ready: previewReady }" :src="previewSrc" muted autoplay loop playsinline
          webkit-playsinline x5-playsinline preload="auto" @playing="previewReady = true" @error="onPreviewError" />
        <span v-if="media.version" class="badge version">{{ media.version }}</span>
        <span v-if="media.duration" class="badge">{{ media.duration }}</span>
      </span>
      <span class="card-body">
        <span class="card-title">{{ title }}</span>
      </span>
    </button>
    <div class="card-meta" @click="emit('detail', media)">
      <span class="card-code">{{ media.code || '' }}</span>
      <span v-if="badge" class="card-task" :class="status">{{ badge }}</span>
      <span v-else-if="media.site && status !== 'done'" class="card-site">{{ media.site }}</span>
      <div v-if="status === 'done' || media.url" class="card-meta-actions">
        <span v-if="status === 'done'" class="card-downloaded" :title="t('card.downloaded')" :aria-label="t('card.downloaded')">
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
            <path d="M5 12.5 10 17.5 19 7" />
          </svg>
        </span>
        <button v-if="media.url" type="button" class="favorite-toggle card-favorite"
          :aria-label="t('card.favoriteAria', { title })" :aria-pressed="favorite" :disabled="pending"
          @click.stop="emit('toggle-favorite', media)">
          <svg viewBox="0 0 24 24" width="15" height="15" :fill="favorite ? 'currentColor' : 'none'" stroke="currentColor"
            stroke-width="1.8" stroke-linejoin="round" aria-hidden="true" focusable="false">
            <path d="m12 3 2.8 5.7 6.2.9-4.5 4.4 1.1 6.2-5.6-3-5.6 3 1.1-6.2L3 9.6l6.2-.9L12 3Z" />
          </svg>
        </button>
      </div>
    </div>
  </article>
</template>

<script setup>
import { computed } from 'vue'
import { url } from '../api'
import { useCardPreview } from '../composables/useCardPreview'
import { t } from '../i18n/index.js'
import { coverUrl, findTaskForMedia, hideImg } from '../utils/format'

const props = defineProps({
  media: Object,
  tasks: Array,
  favorite: Boolean,
  pending: Boolean,
})
const emit = defineEmits(['detail', 'toggle-favorite'])
const previewSrc = computed(() => {
  const media = props.media
  if (!media.preview) return
  return url('/api/v1/preview?' + new URLSearchParams({ url: media.preview, slug: media.slug || '', page: media.url || '' }))
})
const {
  isPreviewActive, previewReady, previewFailed, onPreviewError, onClick,
  onPointerEnter, onPointerLeave, onPointerDown, onPointerMove, onPointerUp, onPointerCancel,
} = useCardPreview(previewSrc)
const title = computed(() => props.media.title || props.media.code || props.media.slug || props.media.url)
const status = computed(() => findTaskForMedia(props.tasks, props.media)?.status)
const BADGE_STATUSES = new Set(['running', 'queued', 'paused', 'error'])
const badge = computed(() => BADGE_STATUSES.has(status.value) ? t(`card.status.${status.value}`) : undefined)
</script>
