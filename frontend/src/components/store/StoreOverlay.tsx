import { StoreBrowser } from './StoreBrowser'
import { StoreQueue, useHubQueue } from './StoreQueue'
import { useStore } from '../../store'

/**
 * The store as an overlay, for the Settings → Backends card that is already choosing a
 * model folder (documentation/STORE.md §2).
 *
 * An overlay rather than a jump to the sidebar view, because Settings holds an unsaved
 * draft: leaving the view throws away the folder, the context size and the extra
 * arguments someone just typed, and nobody would accept that to run a search.
 *
 * It is mounted only while it is open, so the queue poll starts when the overlay opens and
 * stops when it closes, and closing cancels nothing — the download is the engine's.
 *
 * The frame carries no heading: the sheet's title bar is StoreBrowser's own header, with
 * the close button beside it. There is no focus trap either, so the dialog does not claim
 * `aria-modal`; Escape (below) and the title's button are the two exits, as on the
 * side panel this window already has.
 */
export function StoreOverlay({ onClose }: { onClose: () => void }) {
  const t = useStore((s) => s.t)
  const queue = useHubQueue()

  return (
    <div
      className="fixed inset-0 z-40 flex items-center justify-center p-6"
      style={{ background: 'rgba(0,0,0,0.55)' }}
      // A click on the backdrop closes; a click inside does not, or selecting a file name
      // with the mouse would dismiss the overlay on the way up.
      onClick={(event) => {
        if (event.target === event.currentTarget) onClose()
      }}
    >
      <div
        role="dialog"
        aria-label={t('hub.title')}
        className="card flex h-[min(42rem,85vh)] w-[min(72rem,92vw)] min-h-0 flex-col overflow-hidden"
        style={{ background: 'var(--surface)' }}
        // Focus starts in the search field (autoFocus below), so this is the only key the
        // dialog needs: Escape closes it, as it does in the view.
        onKeyDown={(event) => {
          if (event.key === 'Escape') {
            event.preventDefault()
            onClose()
          }
        }}
      >
        <div className="flex min-h-0 flex-1">
          <StoreBrowser onInstalled={queue.refresh} queue={queue} autoFocus onClose={onClose} />
          <StoreQueue queue={queue} />
        </div>
      </div>
    </div>
  )
}
