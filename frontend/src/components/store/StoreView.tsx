import { StoreBrowser } from './StoreBrowser'
import { StoreQueue, useHubQueue } from './StoreQueue'

/**
 * The model store (documentation/STORE.md §2): a search over Hugging Face's GGUF
 * repositories on the left, the download queue on the right.
 *
 * It is a view rather than a modal because a download has to outlive the surface that
 * started it: navigating away leaves the queue running, and the sidebar stays usable. The
 * overlay in Settings → Backends (StoreOverlay.tsx) is the same two components in a frame
 * that does not throw away an unsaved settings draft.
 */
export function StoreView() {
  const queue = useHubQueue()

  return (
    <div className="flex min-h-0 flex-1">
      <StoreBrowser onInstalled={queue.refresh} queue={queue} />
      <StoreQueue queue={queue} />
    </div>
  )
}
