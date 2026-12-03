import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react'
import { App, formatBytes, formatNumber, timeAgo, type hub } from '../../lib/api'
import { errText, useStore } from '../../store'

/**
 * The browsing half of the model store: a search over Hugging Face's GGUF repositories,
 * the repositories it found, one repository's files, and Install.
 *
 * It holds no queue. A download it starts is watched by whoever mounted it
 * (`useHubQueue` in StoreQueue.tsx), because "is this moving, and where to?" is the same
 * question on both doors, and the answer lives with the surface that has the room for it.
 *
 * One component for both doors (documentation/STORE.md §2) rather than a view and a copy
 * of it inside an overlay: the two differ in their frame, not in what a search is.
 */
export function StoreBrowser({
  onInstalled,
  autoFocus = false,
  onClose,
}: {
  /** Called after Install is accepted, so the queue beside it shows the row at once. */
  onInstalled: () => Promise<void>
  /** The overlay opens with the cursor in the search field; the view's own page does not. */
  autoFocus?: boolean
  /**
   * Present when this is the content of a frame to be dismissed. The title and the button
   * that closes it then sit together, which is why the overlay draws no heading of its own:
   * two titles a line apart is a page that looks broken.
   */
  onClose?: () => void
}) {
  const t = useStore((s) => s.t)
  const lang = useStore((s) => s.lang)

  const [query, setQuery] = useState('')
  const [repos, setRepos] = useState<hub.Repo[]>([])
  const [searched, setSearched] = useState(false)
  const [searching, setSearching] = useState(false)

  const [repo, setRepo] = useState<hub.Repo | null>(null)
  const [files, setFiles] = useState<hub.File[]>([])
  const [filesBusy, setFilesBusy] = useState(false)
  // Which answer the file list is waiting for. A slow repository must not overwrite the
  // list of one the user clicked after it, and a click on a third one must not be
  // cancelled by a faster answer for the second.
  const filesToken = useRef(0)

  const runSearch = useCallback(async (text: string) => {
    setSearching(true)
    try {
      const found = await App.HubSearch(text, 'downloads', 25)
      setRepos(found)
      setSearched(true)
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    } finally {
      setSearching(false)
    }
  }, [])

  // An opened store with an empty field is a list of nothing, which reads as a broken
  // search. The sorted-by-downloads listing is what the view can already answer.
  useEffect(() => {
    void runSearch('')
  }, [runSearch])

  const search = (event: FormEvent) => {
    event.preventDefault()
    void runSearch(query)
  }

  const openRepo = async (next: hub.Repo) => {
    const token = ++filesToken.current
    setRepo(next)
    setFiles([])
    setFilesBusy(true)
    try {
      const list = await App.HubRepoFiles(next.id, 'main')
      if (filesToken.current !== token) return
      setFiles(list)
    } catch (err) {
      if (filesToken.current === token) useStore.getState().toast('error', errText(err))
    } finally {
      if (filesToken.current === token) setFilesBusy(false)
    }
  }

  const install = async (file: hub.File) => {
    if (!repo) return
    try {
      // No target folder: the store's own, which the queue header names. A person who
      // wants another one changes the folder in Settings -> Backends, where the picker
      // already is.
      await App.StartHubDownload({
        repo: repo.id,
        revision: 'main',
        path: file.path,
        targetDir: '',
        size: file.size,
        digest: file.digest,
      })
      await onInstalled()
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    }
  }

  return (
    <section className="flex min-w-0 flex-1 flex-col">
      <header className="border-b px-4 py-3" style={{ borderColor: 'var(--border)' }}>
        <div className="flex items-start gap-2">
          <div className="min-w-0 flex-1">
            <h1 className="text-[15px] font-semibold">{t('hub.title')}</h1>
            <p className="faint mb-2 text-[12px]">{t('hub.subtitle')}</p>
          </div>
          {onClose && (
            <button
              type="button"
              className="btn btn-sm shrink-0"
              onClick={onClose}
              aria-label={t('common.close')}
              title={t('common.close')}
            >
              ✕
            </button>
          )}
        </div>
        <form className="flex gap-2" onSubmit={search}>
          <input
            className="input"
            type="search"
            autoFocus={autoFocus}
            aria-label={t('hub.searchPlaceholder')}
            placeholder={t('hub.searchPlaceholder')}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
          <button type="submit" className="btn btn-primary" disabled={searching}>
            {searching ? '…' : t('hub.searchAction')}
          </button>
        </form>
      </header>

      <div className="min-h-0 flex-1 overflow-y-auto scroll-thin">
        <div className="grid grid-cols-1 gap-3 p-4 lg:grid-cols-[minmax(0,1fr)_minmax(0,1.2fr)]">
          <div>
            <h2 className="faint mb-1 text-[10px] tracking-wide uppercase">
              {t('hub.resultsHeading')}
            </h2>
            {searched && repos.length === 0 && (
              <p className="faint text-[12px]">{t('hub.searchEmpty')}</p>
            )}
            <ul className="space-y-1">
              {repos.map((item) => (
                <li key={item.id}>
                  <button
                    type="button"
                    onClick={() => void openRepo(item)}
                    aria-current={repo?.id === item.id ? 'true' : undefined}
                    className="w-full rounded-md px-2 py-2 text-left transition-colors hover:bg-[var(--surface-2)]"
                    style={repo?.id === item.id ? { background: 'var(--surface-3)' } : undefined}
                  >
                    <div className="flex items-center gap-2">
                      <span className="truncate text-[13px]">{item.id}</span>
                      {item.needsAccess && (
                        <span className="badge badge-warn" title={t('hub.needsToken')}>
                          {t('hub.gated')}
                        </span>
                      )}
                    </div>
                    <div className="faint mt-0.5 flex items-center gap-2 text-[11px]">
                      <span>{t('hub.downloads', { count: formatNumber(item.downloads) })}</span>
                      <span>·</span>
                      <span>{t('hub.likes', { count: formatNumber(item.likes) })}</span>
                      {/* Unix seconds rather than a date string: the view owns the
                          format, and the engine never formats anything. */}
                      <span>·</span>
                      <span>{timeAgo(item.lastModified * 1000, lang)}</span>
                    </div>
                  </button>
                </li>
              ))}
            </ul>
          </div>

          <div className="min-w-0">
            {repo === null ? (
              <p className="faint text-[12px]">{t('hub.selectRepo')}</p>
            ) : (
              <>
                <h2 className="faint mb-1 truncate text-[10px] tracking-wide uppercase">
                  {t('hub.filesHeading', { repo: repo.id })}
                </h2>
                {filesBusy && <p className="faint text-[12px]">{t('common.loading')}</p>}
                {!filesBusy && files.length === 0 && (
                  <p className="faint text-[12px]">{t('hub.noFiles')}</p>
                )}
                <ul className="space-y-1">
                  {files.map((file) => (
                    <li key={file.path} className="card flex items-center gap-2 px-3 py-2">
                      <div className="min-w-0 flex-1">
                        <div className="mono truncate text-[12px]" title={file.path}>
                          {file.name}
                        </div>
                        <div className="faint mt-0.5 flex items-center gap-2 text-[11px]">
                          <span>{formatBytes(file.size)}</span>
                          {file.projector && (
                            <>
                              <span>·</span>
                              <span className="badge" title={t('hub.projectorHint')}>
                                {t('hub.projector')}
                              </span>
                            </>
                          )}
                        </div>
                      </div>
                      <button
                        type="button"
                        className="btn btn-sm shrink-0"
                        // A gated repository needs a token this build has no field for, so
                        // the button says why instead of starting a download that would
                        // fail with the Hub's own 401.
                        disabled={repo.needsAccess}
                        title={repo.needsAccess ? t('hub.needsToken') : undefined}
                        onClick={() => void install(file)}
                      >
                        {t('hub.install')}
                      </button>
                    </li>
                  ))}
                </ul>
              </>
            )}
          </div>
        </div>
      </div>
    </section>
  )
}
