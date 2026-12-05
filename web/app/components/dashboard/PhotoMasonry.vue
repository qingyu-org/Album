<script setup lang="ts">
import type { Photo } from '~~/shared/types/domain'
import ThumbImage from '~/components/ui/ThumbImage.vue'

/**
 * The dashboard's photo wall: the same page of photos as the table, drawn as
 * cards. It shares the page's selection (keyed by photo id) and row actions,
 * so a batch action means the same thing in either view.
 */
const props = withDefaults(
  defineProps<{
    photos: Photo[]
    selection: Record<string, boolean>
    actions: (photo: Photo) => unknown
    loading?: boolean
  }>(),
  { loading: false },
)

const emit = defineEmits<{
  toggle: [photo: Photo, value: boolean, event: MouseEvent]
}>()

const dayjs = useDayjs()
const { t } = useI18n()

// Every card has its own menu, so the trigger needs a name that says which
// photo it belongs to; an icon-only button is indistinguishable in the
// accessibility tree from the other nineteen.
const actionsLabel = (photo: Photo) =>
  `${t('dashboard.photos.actions.more')}: ${
    photo.title || t('dashboard.photos.table.cells.unknown')
  }`

const aspectRatio = (photo: Photo) => {
  if (photo.aspectRatio) return photo.aspectRatio
  if (photo.width && photo.height) return photo.width / photo.height
  return 4 / 3
}

const photoDate = (photo: Photo) =>
  photo.dateTaken ? dayjs(photo.dateTaken).format('YYYY-MM-DD') : ''

const isSelected = (photo: Photo) => props.selection[photo.id] === true

const toggle = (photo: Photo, event: MouseEvent) => {
  if (event.shiftKey) event.preventDefault()
  emit('toggle', photo, !isSelected(photo), event)
}
</script>

<template>
  <div class="relative min-h-0 flex-1 overflow-auto px-1 pb-2">
    <div
      v-if="loading"
      class="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-4 xl:grid-cols-5"
      aria-hidden="true"
    >
      <div
        v-for="index in 10"
        :key="index"
        class="h-40 animate-pulse rounded-xl bg-neutral-200/70 dark:bg-neutral-800/70"
      />
    </div>

    <p
      v-else-if="photos.length === 0"
      class="py-12 text-center text-sm text-muted"
    >
      {{ $t('dashboard.photos.empty') }}
    </p>

    <div
      v-else
      class="columns-2 gap-3 sm:columns-3 lg:columns-4 xl:columns-5"
    >
      <article
        v-for="photo in photos"
        :key="photo.id"
        class="mb-3 break-inside-avoid overflow-hidden rounded-xl border transition-colors"
        :class="
          isSelected(photo)
            ? 'border-primary/60 bg-primary/5'
            : 'border-neutral-200/80 bg-white dark:border-neutral-800/80 dark:bg-neutral-900'
        "
      >
        <div class="relative">
          <button
            type="button"
            class="group relative block w-full cursor-pointer overflow-hidden"
            :style="{ aspectRatio: aspectRatio(photo) }"
            :aria-pressed="isSelected(photo)"
            :aria-label="
              photo.title || $t('dashboard.photos.table.thumbnailAlt')
            "
            @click="toggle(photo, $event)"
          >
            <ThumbImage
              :src="photo.thumbnailUrl || ''"
              :alt="photo.title || $t('dashboard.photos.table.thumbnailAlt')"
              :thumbhash="photo.thumbnailHash || ''"
              class="absolute inset-0 h-full w-full object-cover transition-transform duration-300 group-hover:scale-105"
            />
            <span
              class="absolute left-2 top-2 flex size-6 items-center justify-center rounded-full border transition-colors"
              :class="
                isSelected(photo)
                  ? 'border-primary bg-primary text-white'
                  : 'border-white/70 bg-black/25 text-transparent'
              "
            >
              <Icon
                name="tabler:check"
                class="size-4"
              />
            </span>
            <PhotoLivePhotoIndicator
              v-if="photo.isLivePhoto"
              class="absolute bottom-2 left-2"
              :photo="photo"
              :is-video-playing="false"
            />
          </button>

          <div class="absolute right-2 top-2 z-10">
            <UDropdownMenu
              size="sm"
              :content="{ align: 'end' }"
              :items="actions(photo)"
            >
              <UButton
                variant="soft"
                color="neutral"
                size="xs"
                icon="tabler:dots-vertical"
                :aria-label="actionsLabel(photo)"
                :title="actionsLabel(photo)"
              />
            </UDropdownMenu>
          </div>
        </div>

        <div class="px-2.5 py-2">
          <p
            class="truncate text-sm font-medium text-default"
            :title="photo.title || undefined"
          >
            {{ photo.title || $t('dashboard.photos.table.cells.unknown') }}
          </p>
          <p
            v-if="photoDate(photo)"
            class="mt-0.5 text-xs text-muted"
          >
            {{ photoDate(photo) }}
          </p>
        </div>
      </article>
    </div>
  </div>
</template>
