import { useCallback, useEffect, useRef, useState } from 'react'
import { App, formatBytes, type hub } from '../../lib/api'
import { errText, useStore } from '../../store'

/**
 * How often the queue is asked. A download outlives the call that started it, so the only
 * way to see one move — or finish — is to ask again; a poll cannot miss the end of one the
 * way a single awaited answer can.
 */
const POLL_MS = 1200

export type HubQueue = {
  status: hub.Status | null
  error: string
  busyRow: string
  refresh: () => Promise<void>
  control: (action: 'pause' | 'resume' | 'cancel', id: string) => Promise<void>
}

/**
 * The Go queue, polled.
 *
 * It is a hook rather than shared frontend state because the queue belongs to the engine:
 * the view and the Settings overlay are two surfaces on one run, never two runs, and
 * whichever one is mounted is the one polling. Unmounting stops the timer and cancels
 * nothing — a download does not notice that nobody is watching.
 */
export function useHubQueue(): HubQueue {
  const [status, setStatus] = useState<hub.Status | null>(null)
  const [error, setError] = useState('')
  const [busyRow, setBusyRow] = useState('')
  const alive = useRef(true)

  useEffect(() => {
    alive.current = true
    const tick = async () => {
      try {
        const next = await App.GetHubStatus()
        if (!alive.current) return
        setStatus(next)
        setError('')
        useStore.getState().setHubPending(queuePending(next))
      } catch (err) {
        // Once per failing poll, into a line under the header rather than a toast every
        // 1.2 seconds: a locked database is the likely cause, and it is not news.
        if (!alive.current) return
        setError(errText(err))
      }
    }
    void tick()
    const timer = window.setInterval(() => void tick(), POLL_MS)
    return () => {
      alive.current = false
      window.clearInterval(timer)
    }
  }, [])

  const refresh = useCallback(async () => {
    const next = await App.GetHubStatus()
    setStatus(next)
    useStore.getState().setHubPending(queuePending(next))
  }, [])

  const control = useCallback(
    async (action: 'pause' | 'resume' | 'cancel', id: string) => {
      setBusyRow(id)
      try {
        if (action === 'pause') await App.PauseHubDownload(id)
        else if (action === 'resume') await App.ResumeHubDownload(id)
        else await App.CancelHubDownload(id)
        await refresh()
      } catch (err) {
        useStore.getState().toast('error', errText(err))
      } finally {
        setBusyRow('')
      }
    },
    [refresh],
  )

  return { status, error, busyRow, refresh, control }
}

/**
 * The download queue: what is on its way, where it is going, and the three controls a row
 * offers. It renders the hook's reading rather than polling itself, so the surface that
 * starts a download can ask for a fresh one the moment Install returns.
 */
export function StoreQueue({ queue }: { queue: HubQueue }) {
  const t = useStore((s) => s.t)
  const tDynamic = useStore((s) => s.tDynamic)
  const { status, error, busyRow, control } = queue
  const downloads = status?.downloads ?? []

  return (
    <aside
      className="flex w-[22rem] shrink-0 flex-col border-l"
      style={{ borderColor: 'var(--border)', background: 'var(--surface)' }}
    >
      <header className="border-b px-4 py-3" style={{ borderColor: 'var(--border)' }}>
        <h2 className="text-[13px] font-semibold">{t('hub.queueHeading')}</h2>
        {status?.dir && (
          <p className="faint mono truncate text-[11px]" title={status.dir}>
            {t('hub.savingTo', { dir: status.dir })}
          </p>
        )}
      </header>
      <div className="min-h-0 flex-1 overflow-y-auto scroll-thin p-3">
        {error !== '' && (
          <p className="mb-2 text-[11px]" style={{ color: 'var(--danger)' }}>
            {t('hub.queueError', { error })}
          </p>
        )}
        {status?.persistError && (
          <p className="mb-2 text-[11px]" style={{ color: 'var(--warn)' }}>
            {t('hub.persistError', { error: status.persistError })}
          </p>
        )}
        {downloads.length === 0 && error === '' && (
          <p className="faint text-[12px]">{t('hub.queueEmpty')}</p>
        )}
        <ul className="space-y-2">
          {downloads.map((row) => {
            const percent =
              row.size > 0 ? Math.min(100, Math.round((row.done / row.size) * 100)) : 0
            const running = row.state === 'downloading' || row.state === 'queued'
            const resumable = row.state === 'paused' || row.state === 'failed'
            return (
              <li key={row.id} className="card p-2">
                <div className="mono truncate text-[12px]" title={row.path}>
                  {row.path.split('/').pop()}
                </div>
                <div className="faint truncate text-[11px]" title={row.target || row.repo}>
                  {row.repo}
                </div>
                <div className="mt-1 flex items-center gap-2">
                  <span className={`badge ${hubStateBadge(row.state)}`}>
                    {tDynamic(`hub.state.${row.state}`)}
                  </span>
                  <span className="faint text-[11px]">
                    {t('hub.progress', {
                      done: formatBytes(row.done),
                      size: row.size > 0 ? formatBytes(row.size) : '?',
                    })}
                  </span>
                </div>
                {running && (
                  <div
                    className="mt-1.5 h-1 w-full overflow-hidden rounded-full"
                    style={{ background: 'var(--surface-3)' }}
                    role="progressbar"
                    aria-valuemin={0}
                    aria-valuemax={100}
                    aria-valuenow={percent}
                  >
                    <div
                      className="h-full transition-[width] duration-300"
                      style={{ width: `${percent}%`, background: 'var(--accent)' }}
                    />
                  </div>
                )}
                {row.error && (
                  <p
                    className="mt-1 text-[11px] whitespace-pre-wrap break-words"
                    style={{ color: 'var(--danger)' }}
                  >
                    {row.error}
                  </p>
                )}
                {(running || resumable) && (
                  <div className="mt-2 flex gap-1">
                    {running ? (
                      <button
                        type="button"
                        className="btn btn-sm"
                        disabled={busyRow === row.id}
                        onClick={() => void control('pause', row.id)}
                      >
                        {t('hub.pause')}
                      </button>
                    ) : (
                      <button
                        type="button"
                        className="btn btn-sm"
                        disabled={busyRow === row.id}
                        onClick={() => void control('resume', row.id)}
                      >
                        {t('hub.resume')}
                      </button>
                    )}
                    <button
                      type="button"
                      className="btn btn-sm btn-ghost"
                      disabled={busyRow === row.id}
                      title={t('hub.cancelHint')}
                      onClick={() => void control('cancel', row.id)}
                    >
                      {t('hub.cancel')}
                    </button>
                  </div>
                )}
              </li>
            )
          })}
        </ul>
      </div>
    </aside>
  )
}

/** How many rows are still to run — the number the sidebar's badge counts. */
function queuePending(status: hub.Status | null): number {
  return (status?.downloads ?? []).filter(
    (row) => row.state === 'queued' || row.state === 'downloading',
  ).length
}

/**
 * The Store button's count.
 *
 * The badge is on screen for the whole session, so it must not cost a timer for the whole
 * session: the number is published by whichever store surface is open (`useHubQueue` writes
 * it on every poll), and this hook only polls while there is work and no surface is there to
 * notice it end — a download started before the user walked back to the chat. With an empty
 * queue, or with the store view open, nothing here runs at all.
 *
 * A paused row is not counted: the doc asks for work, and a queue of paused rows is a list
 * of things to decide about rather than something happening.
 */
export function useHubDownloadCount(): number {
  const pending = useStore((s) => s.hubPending)
  const view = useStore((s) => s.view)
  const watching = pending > 0 && view !== 'store'

  useEffect(() => {
    if (!watching) return
    let live = true
    const tick = async () => {
      try {
        const next = await App.GetHubStatus()
        if (!live) return
        useStore.getState().setHubPending(queuePending(next))
      } catch (err) {
        // A badge has nowhere to put a sentence. The count stops rather than freezing on a
        // number nobody can vouch for; the queue's own surface writes it again the next
        // time one opens.
        console.error('[KiChat] download count:', err)
        if (live) useStore.getState().setHubPending(0)
      }
    }
    void tick()
    const timer = window.setInterval(() => void tick(), POLL_MS)
    return () => {
      live = false
      window.clearInterval(timer)
    }
  }, [watching])

  return pending
}

/**
 * The colour of a row's state badge. It is keyed by the engine's own state strings, which
 * the bridge sends verbatim, so a state this build does not know falls back to the neutral
 * badge rather than to an unstyled one.
 *
 * Exported because the picture shelf draws the same states on a set's parts: one row, one
 * colour, whichever surface shows it.
 */
export function hubStateBadge(state: string): string {
  switch (state) {
    case 'done':
      return 'badge-ok'
    case 'failed':
      return 'badge-danger'
    case 'paused':
      return 'badge-warn'
    case 'downloading':
    case 'queued':
      return 'badge-accent'
    default:
      return ''
  }
}
