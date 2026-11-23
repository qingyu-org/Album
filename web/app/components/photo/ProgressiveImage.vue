<script setup lang="ts">
import { WebGLImageViewer } from '@memora/webgl-image'
import type { DebugInfoLabels } from '@memora/webgl-image'
import type { LoadingIndicatorRef } from './LoadingIndicator.vue'
import type { ImageLoaderManager } from '~/libs/image-loader-manager'

interface Props {
  src: string
  thumbnailSrc?: string
  thumbhash?: string | null
  alt?: string
  width?: number
  height?: number
  className?: string
  enablePan?: boolean
  enableZoom?: boolean
  isCurrentImage?: boolean
  loadingIndicatorRef: LoadingIndicatorRef | null
  onProgress?: (progress: number) => void
  onError?: () => void
  onZoomChange?: (isZoomed: boolean, level?: number) => void
  onBlobSrcChange?: (blobSrc: string | null) => void
  onImageLoaded?: () => void
  isLivePhoto?: boolean
  livePhotoVideoUrl?: string
  isHDR?: boolean
}

const props = withDefaults(defineProps<Props>(), {
  enablePan: true,
  enableZoom: true,
  isCurrentImage: true,
  thumbnailSrc: '',
  thumbhash: null,
  alt: 'Image',
  width: undefined,
  height: undefined,
  className: '',
  onProgress: undefined,
  onError: undefined,
  onZoomChange: undefined,
  onBlobSrcChange: undefined,
  onImageLoaded: undefined,
  isLivePhoto: false,
  livePhotoVideoUrl: '',
  isHDR: false,
})

const containerRef = ref<HTMLDivElement>()

const highResLoaded = ref(false)
const highResRendered = ref(false)
const hasError = ref(false)
const currentSrc = ref<string | null>()

const { loggedIn } = useUserSession()
const { t } = useI18n()
const webglImageViewerDebug = useSettingRef('system:webglImageViewerDebug')
const isDev = computed(() => import.meta.env.DEV)
const showDebugInfo = computed(() => {
  if (webglImageViewerDebug.value === true) {
    return !!loggedIn.value
  }

  return isDev.value && import.meta.env.VITE_SHOW_DEBUG_INFO === 'true'
})

// The debug panel is part of the interface, so it follows the interface's
// language rather than staying in the component's own fallback.
const debugLabels = computed<DebugInfoLabels>(() => ({
  zoomInfo: t('debug.viewer.diagnostics.zoomInfo'),
  scale: t('debug.viewer.diagnostics.scale'),
  relativeScale: t('debug.viewer.diagnostics.relativeScale'),
  positionInfo: t('debug.viewer.diagnostics.positionInfo'),
  translateX: t('debug.viewer.diagnostics.translateX'),
  translateY: t('debug.viewer.diagnostics.translateY'),
  canvasInfo: t('debug.viewer.diagnostics.canvasInfo'),
  width: t('debug.viewer.diagnostics.width'),
  height: t('debug.viewer.diagnostics.height'),
  devicePixelRatio: t('debug.viewer.diagnostics.devicePixelRatio'),
  imageInfo: t('debug.viewer.diagnostics.imageInfo'),
  originalWidth: t('debug.viewer.diagnostics.originalWidth'),
  originalHeight: t('debug.viewer.diagnostics.originalHeight'),
  tileInfo: t('debug.viewer.diagnostics.tileInfo'),
  tileEnabled: t('debug.viewer.diagnostics.tileEnabled'),
  useTiles: t('debug.viewer.diagnostics.useTiles'),
  totalTiles: t('debug.viewer.diagnostics.totalTiles'),
  visibleTiles: t('debug.viewer.diagnostics.visibleTiles'),
  tileSize: t('debug.viewer.diagnostics.tileSize'),
  webglInfo: t('debug.viewer.diagnostics.webglInfo'),
  maxTextureSize: t('debug.viewer.diagnostics.maxTextureSize'),
  loadingInfo: t('debug.viewer.diagnostics.loadingInfo'),
  isLoading: t('debug.viewer.diagnostics.isLoading'),
  loadingState: t('debug.viewer.diagnostics.loadingState'),
  currentQuality: t('debug.viewer.diagnostics.currentQuality'),
  imageSrc: t('debug.viewer.diagnostics.imageSrc'),
  yes: t('debug.viewer.diagnostics.yes'),
  no: t('debug.viewer.diagnostics.no'),
  loadingStates: {
    idle: t('debug.viewer.diagnostics.loadingStates.idle'),
    'image-loading': t('debug.viewer.diagnostics.loadingStates.image-loading'),
    'texture-loading': t(
      'debug.viewer.diagnostics.loadingStates.texture-loading',
    ),
    'tile-loading': t('debug.viewer.diagnostics.loadingStates.tile-loading'),
    complete: t('debug.viewer.diagnostics.loadingStates.complete'),
    error: t('debug.viewer.diagnostics.loadingStates.error'),
  },
  qualities: {
    high: t('debug.viewer.diagnostics.qualities.high'),
    medium: t('debug.viewer.diagnostics.qualities.medium'),
    low: t('debug.viewer.diagnostics.qualities.low'),
    unknown: t('debug.viewer.diagnostics.qualities.unknown'),
  },
}))

// 使用 WebGLImageViewer 的引用
const webglViewerRef = ref()
const loaderManagerRef = ref<ImageLoaderManager | null>(null)

const showThumbnail = computed(() => {
  return props.thumbnailSrc && (!highResRendered.value || hasError.value)
})

const showWebGLViewer = computed(() => {
  return (
    highResLoaded.value &&
    currentSrc.value &&
    props.isCurrentImage &&
    !hasError.value
  )
})

const loadImage = () => {
  loaderManagerRef.value = useImageLoader(
    props.src,
    props.isCurrentImage,
    highResLoaded.value,
    hasError.value,
    props.loadingIndicatorRef,
    props.onProgress,
    props.onError,
    (src) => (currentSrc.value = src),
    (loaded) => (highResLoaded.value = loaded),
    (error) => (hasError.value = error),
    (rendered) => (highResRendered.value = rendered),
    props.onImageLoaded,
  )
}

// 监听 isCurrentImage 的变化，当变为 true 时触发图片加载
watch(
  () => props.isCurrentImage,
  (isCurrent, wasCurrent) => {
    if (!isCurrent && wasCurrent) {
      // 当图片不再是当前图片时，中断加载
      loaderManagerRef.value?.cleanup()
      loaderManagerRef.value = null
    } else if (
      isCurrent &&
      !wasCurrent &&
      !highResLoaded.value &&
      !hasError.value
    ) {
      // 当图片变为当前图片且尚未加载高分辨率图片时，触发加载
      loadImage()
    }
  },
  { immediate: false },
)

// 监听 src 的变化，当源地址改变时重置状态并重新加载
watch(
  () => props.src,
  (newSrc, oldSrc) => {
    if (newSrc !== oldSrc) {
      // 中断之前的加载
      loaderManagerRef.value?.cleanup()
      loaderManagerRef.value = null

      // 重置状态
      highResLoaded.value = false
      highResRendered.value = false
      hasError.value = false
      currentSrc.value = null

      // 如果是当前图片，立即开始加载
      if (props.isCurrentImage) {
        loadImage()
      }
    }
  },
  { immediate: false },
)

// 初始加载
loadImage()

const handleWebGLStateChange = useWebGLWorkState(props.loadingIndicatorRef)

// 处理缩放状态变化
const handleZoomChange = (originalScale: number, relativeScale: number) => {
  const isZoomed = relativeScale > 1.1 // 认为缩放超过 1.1 倍算作缩放状态
  if (props.onZoomChange) {
    props.onZoomChange(isZoomed, Math.round(originalScale * 10) / 10) // 传递绝对倍率并保留一位小数
  }
}

// 组件卸载时清理
onUnmounted(() => {
  loaderManagerRef.value?.cleanup()
  loaderManagerRef.value = null
})
</script>

<template>
  <div
    ref="containerRef"
    class="relative w-full h-full flex items-center justify-center"
  >
    <!-- 缩略图 (加载时显示) -->
    <!-- <img
      v-if="showThumbnail"
      :src="thumbnailSrc"
      :alt="alt"
      class="absolute inset-0 w-full h-full object-contain"
    /> -->
    <!-- use <ThumbImage /> instead -->
    <ThumbImage
      v-if="showThumbnail"
      :src="thumbnailSrc"
      :thumbhash="thumbhash"
      :alt="alt || $t('ui.photo.altFallback')"
      class="absolute inset-0 w-full h-full object-contain"
      thumbhash-class="opacity-50"
      image-contain
    />

    <!-- WebGL 图片查看器 -->
    <WebGLImageViewer
      v-if="showWebGLViewer"
      ref="webglViewerRef"
      :src="currentSrc!"
      :class="className"
      class="w-full h-full"
      :width="width"
      :height="height"
      :center-on-init="true"
      :limit-to-bounds="true"
      :smooth="true"
      :min-scale="1"
      :max-scale="12"
      :wheel="{ step: 0.2, wheelDisabled: false, touchPadDisabled: false }"
      :pinch="{ step: 0.2 }"
      :double-click="{ mode: 'toggle', step: 2.4, animationTime: 400 }"
      :panning="{ velocityDisabled: false }"
      :debug="showDebugInfo"
      :debug-labels="debugLabels"
      @zoom-change="handleZoomChange"
      @loading-state-change="handleWebGLStateChange"
    />

    <!-- 错误状态 -->
    <div
      v-if="hasError"
      class="flex flex-col items-center justify-center text-white/70 gap-2"
    >
      <Icon
        name="tabler:photo-off"
        class="w-12 h-12"
      />
      <p class="text-sm">{{ $t('photo.image.loadError') }}</p>
    </div>
  </div>
</template>

<style scoped></style>
