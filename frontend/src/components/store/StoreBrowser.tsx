import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react'
import { App, formatBytes, formatNumber, timeAgo, type hub } from '../../lib/api'
import { StoreMigrate } from './StoreMigrate'
import { StorePictures } from './StorePictures'
import type { HubQueue } from './StoreQueue'
import type { MessageKey } from '../../lib/i18n'
import { errText, useStore } from '../../store'

/**
 * How a placement reads. The bridge sends the token, the dictionary owns the sentence —
 * the same split as a download's state.
 */
const placementKeys: Record<string, MessageKey> = {
  fits: 'hub.placement.fits',
  cpu: 'hub.placement.cpu',
  'experts-ram': 'hub.placement.experts-ram',
  unchecked: 'hub.placement.unchecked',
}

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
 *
 * The shelf above the search box is the curated table (§7): the picks for the tier this
 * machine's free device memory falls into, plus any mixture that outgrows it, which the
 * bridge groups separately because its experts run from system RAM. Its rows install
 * through the same `StartHubDownload` a search result uses, companions included, so a pick
 * has no download path of its own.
 */
export function StoreBrowser({
  onInstalled,
  queue,
  autoFocus = false,
  onClose,
}: {
  /** Called after Install is accepted, so the queue beside it shows the row at once. */
  onInstalled: () => Promise<void>
  /**
   * The queue the surface mounted, handed on to the picture shelf so a set's parts show
   * their own progress there. The chat shelf does not need it: its rows are one file each
   * and the panel beside it already draws them.
   */
  queue: HubQueue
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
  // How many downloads are queued or running, polled by StoreQueue. It is the only sign
  // the store gets that a download settled, because the queue outlives this component.
  const pending = useStore((s) => s.hubPending)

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

  // The curated shelf. Read once when the store opens and again when the user asks for
  // another tier — never on a keystroke, because every read costs one tree per row.
  const [shelf, setShelf] = useState<hub.Shelf | null>(null)
  const [shelfBusy, setShelfBusy] = useState(true)
  const [showTiers, setShowTiers] = useState(false)

  // The models already on disk, the row whose Uninstall was clicked once, and the row a
  // deletion is running for.
  const [installed, setInstalled] = useState<hub.Installed[]>([])
  const [installedBusy, setInstalledBusy] = useState(true)
  const [confirmPath, setConfirmPath] = useState('')
  const [removing, setRemoving] = useState('')
  // Updates found on Hugging Face, keyed by the installed model's path, and the row
  // whose update files are being queued.
  const [updates, setUpdates] = useState<Record<string, hub.ModelUpdate>>({})
  const [updatesBusy, setUpdatesBusy] = useState(false)
  const [updating, setUpdating] = useState('')
  const updatesToken = useRef(0)
  // Updates whose old files still have to leave once their new files have landed.
  const pendingCleanup = useRef<Record<string, hub.ModelUpdate>>({})

  // The Hugging Face token a gated repository needs. The view never sees the token back:
  // it is a secret, so the bridge answers only whether one is stored, and that boolean is
  // what decides the Install buttons and which field this header shows.
  const [tokenSet, setTokenSet] = useState(false)
  const [token, setToken] = useState('')
  const [tokenBusy, setTokenBusy] = useState(false)

  // Which shelf is shown, from the app store: Settings → Images opens this one directly.
  const tab = useStore((s) => s.storeTab)
  const setTab = useStore((s) => s.setStoreTab)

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

  // A token saved anywhere in this session has to move the buttons, so the flag is read
  // again after every save rather than kept from the mount.
  const readSecrets = useCallback(async () => {
    try {
      const status = await App.GetSecretStatus()
      setTokenSet(status.hfKeySet)
    } catch {
      // A secret store that cannot be read leaves the flag off, which keeps Install
      // disabled for a gated row. The save below reports its own failure.
    }
  }, [])

  useEffect(() => {
    void readSecrets()
  }, [readSecrets])

  const saveToken = async () => {
    setTokenBusy(true)
    try {
      await App.SetHFToken(token.trim())
      setToken('')
      await readSecrets()
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    } finally {
      setTokenBusy(false)
    }
  }

  const clearToken = async () => {
    setTokenBusy(true)
    try {
      await App.SetHFToken('')
      await readSecrets()
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    } finally {
      setTokenBusy(false)
    }
  }

  // Which card this is has one answer, and the runtime panel already computes it: the
  // shelf is handed the cards' size and their free memory rather than probing for either
  // a second way. The size chooses the tier — an 8 GiB card reporting 7.6 GiB free is
  // still the 8 GiB tier — and the free figure is what each row's placement is measured
  // against (§7.2). 0 for both means nothing was measured, and the shelf then asks for a
  // runtime instead of inventing a tier.
  //
  // A function rather than the effect's own body because a settled download reads it again,
  // and the device figures are only current if they are asked for again too.
  const readShelf = useCallback(async () => {
    const status = await App.GetRuntimeStatus()
    return App.HubRecommendations(status.deviceFreeBytes, status.deviceTotalBytes ?? 0)
  }, [])

  // Nothing here remembers what this app downloaded: an uninstall deletes files, and only
  // the folder knows what is left after one.
  const loadInstalled = useCallback(async () => {
    try {
      setInstalled(await App.HubInstalled())
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    } finally {
      setInstalledBusy(false)
    }
  }, [])

  // The update check reads the remote trees and may hash a file the first time, so
  // it runs after the installed list is drawn and never blocks the rows from showing.
  const loadUpdates = useCallback(async () => {
    const token = ++updatesToken.current
    setUpdatesBusy(true)
    try {
      const list = await App.HubInstalledUpdates()
      if (updatesToken.current !== token) return
      const next: Record<string, hub.ModelUpdate> = {}
      for (const update of list) next[update.path] = update
      setUpdates(next)
    } catch (err) {
      if (updatesToken.current === token) useStore.getState().toast('error', errText(err))
    } finally {
      if (updatesToken.current === token) setUpdatesBusy(false)
    }
  }, [])

  const readFiles = useCallback(async (next: hub.Repo) => {
    const token = ++filesToken.current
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
  }, [])

  // Everything the store reads from disk, read again. A model arriving or leaving changes
  // all of it: the shelf's Install-or-Installed answer, the installed list, and the open
  // repository's rows whose files may just have appeared or gone. The update check only
  // runs while the Installed tab is the one looking at those files.
  const refresh = useCallback(async () => {
    await loadInstalled()
    if (repo !== null) void readFiles(repo)
    if (tab === 'installed') void loadUpdates()
    try {
      setShelf(await readShelf())
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    }
  }, [loadInstalled, loadUpdates, readFiles, readShelf, repo, tab])

  useEffect(() => {
    let cancelled = false
    void (async () => {
      try {
        const answer = await readShelf()
        if (!cancelled) setShelf(answer)
      } catch (err) {
        if (!cancelled) useStore.getState().toast('error', errText(err))
      } finally {
        if (!cancelled) setShelfBusy(false)
      }
    })()
    void loadInstalled()
    return () => {
      cancelled = true
    }
  }, [readShelf, loadInstalled])

  // Opening the Installed tab asks Hugging Face once, then only again when a download
  // settles: checking on every render would hash nothing and still cost a tree call per
  // repository on each visit.
  useEffect(() => {
    if (tab === 'installed') void loadUpdates()
  }, [tab, loadUpdates])

  // The queue count is the only report the store gets that a download settled, and reading
  // on every poll would cost one tree call per shelf row. So it reloads once: on the poll
  // that takes the queue from something to nothing.
  const lastPending = useRef(0)
  const settleUpdates = useCallback(async () => {
    const remaining: Record<string, hub.ModelUpdate> = {}
    for (const [key, update] of Object.entries(pendingCleanup.current)) {
      try {
        const result = await App.HubCleanupModelUpdate(update)
        if (!result.done) remaining[key] = update
      } catch (err) {
        remaining[key] = update
        useStore.getState().toast('error', errText(err))
      }
    }
    pendingCleanup.current = remaining
  }, [])
  useEffect(() => {
    const before = lastPending.current
    lastPending.current = pending
    if (before === 0 || pending > 0) return
    void (async () => {
      await settleUpdates()
      await refresh()
    })()
  }, [pending, refresh, settleUpdates])

  const loadTier = async (gb: number) => {
    setShelfBusy(true)
    try {
      // A chosen tier is its own answer: the same figure for both, so the rows are the
      // ones written for that card and their placement speaks about its whole memory.
      setShelf(await App.HubRecommendations(gb * 1024 ** 3, gb * 1024 ** 3))
      setShowTiers(false)
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    } finally {
      setShelfBusy(false)
    }
  }

  // One click installs every file a pick installs: the shards of a split set — each its
  // own queue row, because the queue is per file — and the projector and DFlash drafter
  // the pick brings as one more file each (§8). A single-file pick is a one-entry list,
  // so there is no second path to keep in step with this one.
  const installPick = async (pick: hub.Pick) => {
    try {
      for (const file of pick.files) {
        if (file.installed) continue
        await App.StartHubDownload({
          repo: pick.repo,
          revision: 'main',
          path: file.path,
          // The read-from-disk shard follows the engram folder when one is set; every
          // other file stays beside its siblings, which is where llama.cpp looks.
          targetDir: file.lazy ? pick.engramDir : '',
          size: file.size,
          digest: file.digest,
        })
      }
      for (const extra of [
        { path: pick.projectorPath, size: pick.projectorSize, digest: pick.projectorDigest },
        { path: pick.drafterPath, size: pick.drafterSize, digest: pick.drafterDigest },
      ]) {
        if (extra.path === '') continue
        await App.StartHubDownload({
          repo: pick.repo,
          revision: 'main',
          path: extra.path,
          targetDir: '',
          size: extra.size,
          digest: extra.digest,
        })
      }
      await onInstalled()
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    }
  }

  // One click queues every part of a set — see StorePictures.tsx, which owns the shelf, its
  // handlers and its reading of the disk.

  const search = (event: FormEvent) => {
    event.preventDefault()
    void runSearch(query)
  }

  const openRepo = (next: hub.Repo) => {
    setRepo(next)
    setFiles([])
    void readFiles(next)
  }

  // Two clicks: the first turns the button into the size that would be deleted, the second
  // deletes it. There is no dialog helper in this window to borrow, and a model is a
  // download measured in tens of gigabytes — a single click that frees that much deserves
  // to be asked about once.
  const uninstall = async (model: hub.Installed) => {
    if (confirmPath !== model.path) {
      setConfirmPath(model.path)
      return
    }
    setConfirmPath('')
    setRemoving(model.path)
    try {
      await App.HubUninstall(model.path)
      useStore.getState().toast('info', t('hub.uninstalled', { name: model.name }))
      await refresh()
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    } finally {
      setRemoving('')
    }
  }

  // Applying an update queues every changed and new file through the same download path
  // an install uses. Each old file stays in place until every new file is verified; then
  // the queue settling deletes the old files that the new set replaced.
  const applyUpdate = async (model: hub.Installed, update: hub.ModelUpdate) => {
    setUpdating(model.path)
    if (update.remove?.length) pendingCleanup.current[update.path] = update
    try {
      for (const file of update.files) await App.StartHubDownload(file)
      await onInstalled()
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    } finally {
      setUpdating('')
    }
  }

  const install = async (file: hub.File) => {
    if (!repo) return
    try {
      // One click installs the complete set: split shards, a shared engram table, and
      // the matching projector or DFlash drafter. Older rows fall back to the file itself.
      const parts = file.files?.length
        ? file.files
        : [{ path: file.path, size: file.size, digest: file.digest, lazy: false, installed: false }]
      for (const part of parts) {
        if (part.installed) continue
        await App.StartHubDownload({
          repo: repo.id,
          revision: 'main',
          path: part.path,
          // A lazy shard or table follows the engram folder when one is set; every
          // other file stays beside its siblings, where llama.cpp looks.
          targetDir: part.lazy ? (file.engramDir ?? '') : '',
          size: part.size,
          digest: part.digest,
        })
      }
      await onInstalled()
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    }
  }

  // How many rows the shelf really has. A measured tier where every tree call failed or
  // every pattern has rotted is a shelf with nothing to show — and the answer to that is
  // the reason line and the tier list, not a section that vanishes with the way out of it.
  const picks = shelf === null ? 0 : shelf.groups.reduce((n, group) => n + group.rows.length, 0)

  return (
    <section className="flex min-w-0 flex-1 flex-col">
      <header className="border-b px-4 py-3" style={{ borderColor: 'var(--border)' }}>
        <div className="flex items-start gap-2">
          <div className="min-w-0 flex-1">
            <h1 className="text-[15px] font-semibold">{t('hub.title')}</h1>
            <p className="faint mb-2 text-[12px]">
              {tab === 'pictures'
                ? t('hub.picturesSubtitle')
                : tab === 'installed'
                  ? t('hub.installedSubtitle')
                  : tab === 'migrate'
                    ? t('hub.migrateSubtitle')
                    : t('hub.subtitle')}
            </p>
            {/* The catalog shelves share this component; Installed and Migrate list what is
                already on disk instead of what could be downloaded. */}
            <div className="mb-2 flex gap-1" role="tablist">
              <button
                type="button"
                role="tab"
                aria-selected={tab === 'models'}
                className={`btn btn-sm ${tab === 'models' ? 'btn-primary' : ''}`}
                onClick={() => setTab('models')}
              >
                {t('hub.tabModels')}
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={tab === 'pictures'}
                className={`btn btn-sm ${tab === 'pictures' ? 'btn-primary' : ''}`}
                onClick={() => setTab('pictures')}
              >
                {t('hub.tabPictures')}
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={tab === 'installed'}
                className={`btn btn-sm ${tab === 'installed' ? 'btn-primary' : ''}`}
                onClick={() => setTab('installed')}
              >
                {t('hub.tabInstalled')}
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={tab === 'migrate'}
                className={`btn btn-sm ${tab === 'migrate' ? 'btn-primary' : ''}`}
                onClick={() => setTab('migrate')}
              >
                {t('hub.tabMigrate')}
              </button>
            </div>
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
        {tab === 'models' && (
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
        )}
        {/* The token the store sends with every request (documentation/STORE.md §8).
            Nothing public needs one; a gated repository does, and that is the whole
            reason this field is here rather than buried in Settings. */}
        {/* The field stays while a token is stored, because a token expires and the only
            way to put a new one in its place was to remove it first. Saving one over the
            old is the refresh: SetHFToken replaces what the keyring holds, and the flag
            below is read again so a gated row follows it at once. */}
        {tab !== 'installed' && tab !== 'migrate' && (
        <div className="mt-2 flex flex-wrap items-center gap-2 text-[11px]">
          {tokenSet && <span className="faint">{t('hub.tokenSet')}</span>}
          <input
            className="input max-w-[16rem]"
            type="password"
            autoComplete="off"
            aria-label={t('hub.tokenLabel')}
            placeholder={t('hub.tokenLabel')}
            value={token}
            onChange={(e) => setToken(e.target.value)}
          />
          <button
            type="button"
            className="btn btn-sm"
            disabled={tokenBusy || token.trim() === ''}
            onClick={() => void saveToken()}
          >
            {t('hub.tokenSave')}
          </button>
          {tokenSet && (
            <button
              type="button"
              className="btn btn-sm"
              disabled={tokenBusy}
              onClick={() => void clearToken()}
            >
              {t('hub.tokenClear')}
            </button>
          )}
          <span className="faint">{t('hub.tokenHint')}</span>
          {/* How to get one, on the field itself: the page that hands a token out is not
              guessable from here, and a user who needs one is exactly a user who does not
              know that. A `title` like every other hint in this window — no new tooltip. */}
          <span className="badge shrink-0 cursor-help" title={t('hub.tokenHelp')}>
            ?
          </span>
        </div>
        )}
      </header>

      <div className="min-h-0 flex-1 overflow-y-auto scroll-thin">
        {/* The picture shelf is its own component (StorePictures.tsx): a set is several
            files from two or three repositories, and the row is the set, not the file
            (documentation/STORE.md §7.5). */}
        {tab === 'pictures' && (
          <StorePictures onInstalled={onInstalled} queue={queue} tokenSet={tokenSet} />
        )}

        {/* Models LM Studio already holds, moved into the store's folder or deleted
            from LM Studio without a new download. */}
        {tab === 'migrate' && <StoreMigrate onMigrated={refresh} />}

        {/* What is already on disk, in its own tab: the same folder the shelf and the
            search would install into, read as a list (§6.4). */}
        {tab === 'installed' && (
        <section className="border-b px-4 py-3" style={{ borderColor: 'var(--border)' }}>
          <div className="flex flex-wrap items-baseline justify-between gap-2">
            <h2 className="text-[13px] font-semibold">{t('hub.installedHeading')}</h2>
            {installed.length > 0 && (
              <span className="faint text-[11px]">
                {t('hub.installedTotal', {
                  count: installed.length,
                  size: formatBytes(installed.reduce((n, model) => n + model.size, 0)),
                })}
              </span>
            )}
          </div>
          {installedBusy && <p className="faint mt-1 text-[12px]">{t('common.loading')}</p>}
          {!installedBusy && installed.length === 0 && (
            <p className="faint mt-1 text-[12px]">{t('hub.installedEmpty')}</p>
          )}
          {!installedBusy && installed.length > 0 && updatesBusy && (
            <p className="faint mt-1 text-[11px]">{t('hub.checkingUpdates')}</p>
          )}
          <ul className="mt-2 space-y-1">
            {installed.map((model) => {
              const update = updates[model.path]
              return (
              <li key={model.path} className="card flex items-center gap-2 px-3 py-2">
                <div className="min-w-0 flex-1">
                  <div className="mono truncate text-[12px]" title={model.path}>
                    {model.name}
                  </div>
                  <div className="faint mt-0.5 flex flex-wrap items-center gap-2 text-[11px]">
                    <span>{formatBytes(model.size)}</span>
                    {model.model !== '' && (
                      <>
                        <span>·</span>
                        <span className="truncate">{model.model}</span>
                      </>
                    )}
                    {update && (
                      <span className="badge badge-warn">{t('hub.updateAvailable')}</span>
                    )}
                  </div>
                </div>
                {update && confirmPath !== model.path && (
                  <button
                    type="button"
                    className="btn btn-sm btn-primary shrink-0"
                    disabled={updating !== '' || removing !== ''}
                    onClick={() => void applyUpdate(model, update)}
                  >
                    {t('hub.update', { size: formatBytes(update.size) })}
                  </button>
                )}
                {confirmPath === model.path ? (
                  <div className="flex shrink-0 items-center gap-1">
                    <button
                      type="button"
                      className="btn btn-sm"
                      disabled={removing !== ''}
                      title={t('hub.uninstallConfirm', { size: formatBytes(model.size) })}
                      onClick={() => void uninstall(model)}
                    >
                      {t('hub.uninstallConfirm', { size: formatBytes(model.size) })}
                    </button>
                    <button type="button" className="btn btn-sm" onClick={() => setConfirmPath('')}>
                      {t('common.cancel')}
                    </button>
                  </div>
                ) : (
                  <button
                    type="button"
                    className="btn btn-sm shrink-0"
                    disabled={removing !== '' || updating === model.path}
                    onClick={() => void uninstall(model)}
                  >
                    {t('hub.uninstall')}
                  </button>
                )}
              </li>
              )
            })}
          </ul>
        </section>
        )}

        {tab === 'models' && (
          <>
        {shelf !== null && (
          <section className="border-b px-4 py-3" style={{ borderColor: 'var(--border)' }}>
            <div className="flex flex-wrap items-baseline justify-between gap-2">
              <h2 className="text-[13px] font-semibold">
                {/* A count of zero picks is a number the app cannot stand behind,
                    whether nothing was measured or nothing could be checked. */}
                {shelf.measured && picks > 0
                  ? t('hub.recommendedFor', { count: picks })
                  : t('hub.startHere')}
              </h2>
              <div className="flex items-center gap-2">
                {shelf.measured && shelf.minVram > 0 && (
                  <span className="faint text-[11px]">{t('hub.tierLabel', { gb: shelf.minVram })}</span>
                )}
                <button type="button" className="btn btn-sm" onClick={() => setShowTiers(!showTiers)}>
                  {showTiers ? t('hub.hideTiers') : t('hub.showAllTiers')}
                </button>
              </div>
            </div>

            {!shelf.measured && <p className="faint mt-1 text-[12px]">{t('hub.needRuntime')}</p>}
            {shelf.measured && picks === 0 && (
              <p className="faint mt-1 text-[12px]">{t('hub.noPicks')}</p>
            )}

            {showTiers && (
              <div className="mt-2 flex flex-wrap gap-1">
                {shelf.tiers.map((gb) => (
                  <button key={gb} type="button" className="btn btn-sm" onClick={() => void loadTier(gb)}>
                    {t('hub.tierLabel', { gb })}
                  </button>
                ))}
              </div>
            )}

            {shelfBusy && <p className="faint mt-2 text-[12px]">{t('common.loading')}</p>}

            {shelf.groups.map((group) => (
              <div key={group.kind} className="mt-3">
                {group.kind === 'mixture' && (
                  <h3 className="faint mb-1 text-[10px] tracking-wide uppercase">
                    {t('hub.tierMixture')}
                  </h3>
                )}
                <ul className="space-y-1">
                  {group.rows.map((pick) => (
                    <li key={pick.id} className="card px-3 py-2">
                      <div className="flex items-start gap-2">
                        <div className="min-w-0 flex-1">
                          <div className="mono truncate text-[12px]" title={`${pick.repo}/${pick.path}`}>
                            {pick.name}
                          </div>
                          <div className="faint mt-0.5 flex flex-wrap items-center gap-2 text-[11px]">
                            <span>{formatBytes(pick.size)}</span>
                            {/* A split set is one pick and several downloads; the count is
                                the only sign in the row that it takes more than one file. */}
                            {pick.files.length > 1 && (
                              <>
                                <span>·</span>
                                <span>{t('hub.shardCount', { count: pick.files.length })}</span>
                              </>
                            )}
                            <span>·</span>
                            <span>
                              {t(placementKeys[pick.placement] ?? 'hub.placement.unchecked', {
                                ram: formatBytes(pick.inRamBytes),
                              })}
                            </span>
                            {/* The part llama.cpp reads per token instead of holding: what
                                makes a 35 GB set fit a 24 GB machine. */}
                            {pick.lazyBytes > 0 && (
                              <>
                                <span>·</span>
                                <span>{t('hub.lazyRead', { size: formatBytes(pick.lazyBytes) })}</span>
                              </>
                            )}
                            {pick.projectorPath !== '' && (
                              <>
                                <span>·</span>
                                <span>{t('hub.projectorIncluded')}</span>
                              </>
                            )}
                            {pick.drafterPath !== '' && (
                              <>
                                <span>·</span>
                                <span>{t('hub.drafterIncluded')}</span>
                              </>
                            )}
                            {pick.needs.includes('prism') && (
                              <span className="badge badge-warn" title={t('hub.needPrismHint')}>
                                {t('hub.needPrism')}
                              </span>
                            )}
                          </div>
                          {/* The table's Why values are i18n keys (hub.why.*); the bridge
                              ships the key itself, which is what keeps the reason in
                              three languages rather than one. */}
                          <p className="faint mt-1 text-[11px]">{t(pick.why as MessageKey)}</p>
                          {/* The split is the card's, the verdict is the machine's: a spill
                              larger than the memory there is cannot run, and the numbers
                              say which limit was hit rather than a flag to look up. */}
                          {pick.overRam && (
                            <p className="mt-1 text-[11px]" style={{ color: 'var(--warn)' }}>
                              {t('hub.ramShort', {
                                ram: formatBytes(pick.inRamBytes),
                                have: formatBytes(shelf.systemRamBytes),
                              })}
                            </p>
                          )}
                        </div>
                        {/* A model already on disk is not offered a second download of
                            the same bytes: the row says what it is instead (§6.4). */}
                        {pick.installed ? (
                          <span className="badge badge-ok shrink-0">
                            {t('hub.installedBadge')}
                          </span>
                        ) : (
                          <button
                            type="button"
                            className="btn btn-sm shrink-0"
                            disabled={pick.blocked !== ''}
                            title={pick.blocked !== '' ? t(pick.blocked as MessageKey) : undefined}
                            onClick={() => void installPick(pick)}
                          >
                            {t('hub.install')}
                          </button>
                        )}
                      </div>
                    </li>
                  ))}
                </ul>
              </div>
            ))}

            {/* With no rows shown, the reason line above already says the shelf is empty;
                this one is about the rows that are there. */}
            {shelf.incomplete && picks > 0 && (
              <p className="faint mt-2 text-[11px]">{t('hub.incomplete')}</p>
            )}
          </section>
        )}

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
                          {file.drafter && (
                            <>
                              <span>·</span>
                              <span className="badge" title={t('hub.drafterHint')}>
                                {t('hub.drafter')}
                              </span>
                            </>
                          )}
                        </div>
                      </div>
                      {file.installed ? (
                        <span className="badge badge-ok shrink-0">
                          {t('hub.installedBadge')}
                        </span>
                      ) : (
                        <button
                          type="button"
                          className="btn btn-sm shrink-0"
                          // A gated repository needs a token, and the header's field is
                          // where one is saved: the button says why instead of starting a
                          // download that would fail with the Hub's own 401.
                          disabled={repo.needsAccess && !tokenSet}
                          title={repo.needsAccess && !tokenSet ? t('hub.needsToken') : undefined}
                          onClick={() => void install(file)}
                        >
                          {t('hub.install')}
                        </button>
                      )}
                    </li>
                  ))}
                </ul>
              </>
            )}
          </div>
        </div>
          </>
        )}
      </div>
    </section>
  )
}
