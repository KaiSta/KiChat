import { useCallback, useEffect, useRef, useState } from 'react'
import { App, formatBytes, type hub } from '../../lib/api'
import type { MessageKey } from '../../lib/i18n'
import { errText, useStore } from '../../store'
import { hubStateBadge, type HubQueue } from './StoreQueue'

/** The engine card's reading: the bound call is the only place its shape is written. */
type EngineStatus = Awaited<ReturnType<typeof App.GetSDInstall>>

/**
 * How a picture part's role reads, and where a set fits. The same split as a placement: the
 * bridge sends the token, the dictionary owns the sentence.
 */
const roleKeys: Record<string, MessageKey> = {
  checkpoint: 'hub.role.checkpoint',
  diffusion: 'hub.role.diffusion',
  vae: 'hub.role.vae',
  llm: 'hub.role.llm',
  clip_l: 'hub.role.clip_l',
  clip_g: 'hub.role.clip_g',
  t5xxl: 'hub.role.t5xxl',
}

const placementKeys: Record<string, MessageKey> = {
  fits: 'hub.picturePlacement.fits',
  cpu: 'hub.picturePlacement.cpu',
  unchecked: 'hub.picturePlacement.unchecked',
}

/**
 * The key a part and a queue row share: one file is one download, and the queue names it
 * by repository and path.
 */
function fileKey(file: { repo: string; path: string }): string {
  return `${file.repo}/${file.path}`
}

/**
 * Which sentence the installed card may print. The folder is the only source of both
 * readings, so one it does not give is left out rather than filled in: a folder whose
 * libraries name no backend used to be printed as "CPU", which is a claim about the
 * processor that the folder does not make.
 */
function engineSentence(engine: { build: string; accelerator: string }): MessageKey {
  if (engine.build !== '' && engine.accelerator !== '') return 'hub.sdEngine.installed'
  if (engine.build !== '') return 'hub.sdEngine.installedNoBackend'
  if (engine.accelerator !== '') return 'hub.sdEngine.installedUnnamed'
  return 'hub.sdEngine.installedUnread'
}

/**
 * The picture shelf of the model store (documentation/STORE.md §7.5): curated image sets,
 * each a diffusion model with the VAE and text encoder it needs.
 *
 * It is its own component because a set answers a different question from a chat model —
 * several files, from two or three repositories, that only draw once they are written into
 * the image settings — and because the store's browser was long enough already. It owns its
 * reading of the shelf for the same reason the queue is a hook: the state belongs to what
 * shows it.
 *
 * A part is downloaded with `StartHubDownload` like any other file, so the queue it belongs
 * to is the queue handed to this shelf: each part's line here reads its own row and offers
 * Pause, Resume and Cancel, because a set is up to 18 GB and an Install that only said
 * "busy" would be a row the user has to guess about for an hour. The queue panel beside the
 * shelf still lists the same rows; this is the one place that names them by role.
 */
export function StorePictures({
  onInstalled,
  queue,
  tokenSet,
}: {
  onInstalled: () => Promise<void>
  /**
   * The download queue, owned by the surface that mounted the store (`useHubQueue`): one
   * poll for the whole screen, so the shelf and the panel beside it cannot disagree. Its
   * controls are what pause and cancel a part.
   */
  queue: HubQueue
  /**
   * Whether a Hugging Face token is stored, owned by the store header beside this shelf:
   * one read, one answer, and a row that needs a token follows it. A set does not read
   * the secret store itself, because two reads would disagree the first time either changed.
   */
  tokenSet: boolean
}) {
  const t = useStore((s) => s.t)
  const tDynamic = useStore((s) => s.tDynamic)

  const [sets, setSets] = useState<hub.PictureSet[]>([])
  const [busy, setBusy] = useState(true)
  // The row an install, an apply or a delete is running for, and the row whose Uninstall
  // was clicked once.
  const [rowBusy, setRowBusy] = useState('')
  const [confirm, setConfirm] = useState('')

  // The free device memory decides the row's placement and nothing else, the same figure
  // and the same call the chat shelf makes.
  const read = useCallback(async () => {
    const status = await App.GetRuntimeStatus()
    return App.HubPictureSets(status.deviceFreeBytes ?? 0)
  }, [])

  const load = useCallback(async () => {
    try {
      setSets(await read())
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    } finally {
      setBusy(false)
    }
  }, [read])

  useEffect(() => {
    void load()
  }, [load])

  // The engine every set draws with: stable-diffusion.cpp itself. A user who installs
  // Qwen-Image and nothing else has a shelf that cannot draw, so this row sits above the
  // sets rather than in the Images panel's own setup.
  const [engine, setEngine] = useState<EngineStatus | null>(null)
  const readEngine = useCallback(async () => {
    try {
      const status = await App.GetSDInstall()
      setEngine(status)
      // The install writes its folder into the saved settings, and this window holds the
      // copy it loaded at start, which Settings → Images draws its draft from. A folder in
      // the stored settings that this copy does not have is that copy being older than the
      // install, so it is taken again instead of disagreeing with the panel until a restart.
      const shown = useStore.getState().settings?.images?.cliFolder
      if (status.folder !== '' && status.folder !== shown) {
        useStore.setState({ settings: await App.GetSettings() })
        // A new folder means a download wrote one, and "upstream is newer" is a question
        // about the build in use: it is asked again here rather than by each install.
        setRelease(await App.CheckSDRelease())
      }
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    }
  }, [])

  useEffect(() => {
    void readEngine()
  }, [readEngine])

  // The download outlives the click, so the card follows it the way the queue is followed:
  // a poll while it runs, and none while it does not. A download started before this shelf
  // was mounted — the store closed and opened again — is followed by the same poll, which is
  // why it lives here and not in the handler.
  useEffect(() => {
    if (engine?.busy !== true) return
    const timer = window.setTimeout(() => void readEngine(), 400)
    return () => window.clearTimeout(timer)
  }, [engine, readEngine])

  const installEngine = async () => {
    try {
      await App.InstallSD()
      await readEngine()
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    }
  }

  // The newer build the card reported. The backend keeps the release document, so the press
  // installs the file that line names; the poll below follows the download, and the new
  // folder it writes is what asks the release question again (readEngine).
  const installLatest = async () => {
    try {
      await App.InstallSDLatest()
      await readEngine()
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    }
  }

  // Whether upstream has a newer build than the pinned one: one request the first time this
  // shelf is opened, which the backend then reuses for an hour. Nothing is downloaded either
  // way, and the card only says the release exists — installing it is the hand install.
  const [release, setRelease] = useState<Awaited<ReturnType<typeof App.CheckSDRelease>> | null>(null)
  useEffect(() => {
    void (async () => {
      try {
        setRelease(await App.CheckSDRelease())
      } catch (err) {
        useStore.getState().toast('error', errText(err))
      }
    })()
  }, [])

  // Every install unpacks its own folder, so an upgrade leaves the previous build behind at
  // 46 MB. The bridge deletes the folders the settings no longer point at and answers the
  // bytes; the card reads the shelf again so the line goes once nothing is left.
  const removeStale = async () => {
    try {
      const freed = await App.RemoveOldSDInstalls()
      // No toast for nothing: the reading already said there was a folder, and the line
      // going is the answer to a press that found it gone (another window, or a status read
      // a moment ago). formatBytes(0) would print a dash and read like a failure.
      if (freed > 0) {
        useStore.getState().toast('info', t('hub.sdEngine.staleFreed', { size: formatBytes(freed) }))
      }
      await readEngine()
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    }
  }

  const downloads = queue.status?.downloads ?? []
  // The queue row of every part, read once per render: a row and a file name the same file,
  // and the line below draws whichever one this shelf has.
  const rowsByFile = new Map(downloads.map((row) => [fileKey(row), row]))
  const partKeys = new Set(sets.flatMap((set) => set.files.map(fileKey)))
  // The parts of this shelf that are still moving: a queued part counts, because the queue
  // runs one file at a time and a set of four spends most of its life waiting behind itself.
  const moving = downloads.filter(
    (row) =>
      partKeys.has(fileKey(row)) && (row.state === 'downloading' || row.state === 'queued'),
  ).length

  // A download this shelf started settles outside it — the queue is the engine's — so the
  // poll that takes this shelf's own parts from moving to nothing is the one that reads the
  // disks again. The queue as a whole may still be busy with another model, and that must
  // not hold this shelf back from showing what is now on disk.
  const lastMoving = useRef(0)
  useEffect(() => {
    const before = lastMoving.current
    lastMoving.current = moving
    if (before === 0 || moving > 0) return
    void load()
  }, [moving, load])

  const install = async (set: hub.PictureSet) => {
    setRowBusy(set.id)
    try {
      for (const file of set.files) {
        await App.StartHubDownload({
          repo: file.repo,
          revision: 'main',
          path: file.path,
          // The part carries its own folder: it is the picture root, not the models one,
          // and the view must not have to know either.
          targetDir: file.targetDir,
          size: file.size,
          digest: file.digest,
        })
      }
      await onInstalled()
      // The queue may already hold finished rows for these files from an earlier
      // download, in which case nothing moves and the edge below never fires. Reading
      // the disks here is what turns the button into `Use for drawing` either way.
      setSets(await read())
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    } finally {
      setRowBusy('')
    }
  }

  // The step that turns downloaded files into a drawing: the backend writes each part into
  // the settings field its role names and selects the managed server.
  const applySet = async (set: hub.PictureSet) => {
    setRowBusy(set.id)
    try {
      // The backend writes the whole model group and answers what it stored. Adopting that
      // answer is what makes Settings → Images show this model: the window holds one copy
      // of the settings, loaded at start, and the panel draws its draft from that copy.
      // Without it the button worked and the panel looked like it had not.
      const stored = await App.ApplyHubImageSet(set.id)
      useStore.setState({ settings: stored })
      useStore.getState().toast('info', t('hub.pictureApplied', { name: set.name }))
      setSets(await read())
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    } finally {
      setRowBusy('')
    }
  }

  // Two clicks, like a chat model's Uninstall: the first asks with the size, the second
  // deletes every part.
  const uninstall = async (set: hub.PictureSet) => {
    if (confirm !== set.id) {
      setConfirm(set.id)
      return
    }
    setConfirm('')
    setRowBusy(set.id)
    try {
      await App.HubUninstallPicture(set.id)
      // The uninstall blanks the fields that named one of those files, so this window's
      // copy is now wrong in the other direction. It answers bytes rather than settings,
      // so they are read again before the panel can be opened on them.
      useStore.setState({ settings: await App.GetSettings() })
      useStore.getState().toast('info', t('hub.uninstalled', { name: set.name }))
      setSets(await read())
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    } finally {
      setRowBusy('')
    }
  }

  // Where the sets install, read off a row rather than assumed here: the backend owns the
  // folder, and the sentence says where the bytes will be.
  const dir = sets.length > 0 && sets[0].files.length > 0 ? sets[0].files[0].targetDir : ''

  // Whether the card offers KiChat's own download: nothing installed, or a folder that is
  // not the pinned Vulkan build of this version — a hand unzip, a build from source, an
  // older release, or a CPU build of the same tag, whose name alone would pass for ours.
  // Hiding the button for every working folder left those users with no one-click copy.
  // Pressing it only moves the setting; the folder on disk stays.
  // `olderPinned` is the case an install of a newer release leaves behind: the table's own
  // build is then the older one, and offering it would undo the upgrade.
  const installOffered =
    engine !== null &&
    !engine.olderPinned &&
    engine.unsupported === '' &&
    (!engine.installed || engine.build !== engine.version || engine.accelerator !== 'vulkan')

  // Two offers, one button: the newer release when upstream is ahead, and the pinned build
  // otherwise. `offeredVersion` is the sentence under it, which names the version it fetches.
  // A platform with no archive gets neither — the sentence and the release page are its way
  // out, and a button that could only fail is not offered.
  const latest =
    release !== null && release.newer && engine !== null && engine.unsupported === ''
      ? release.latest
      : ''
  const offeredVersion =
    latest !== '' ? latest : installOffered && engine?.installed ? engine.version : ''

  return (
    <section className="border-b px-4 py-3" style={{ borderColor: 'var(--border)' }}>
      <h2 className="text-[13px] font-semibold">{t('hub.picturesHeading')}</h2>
      {dir !== '' && <p className="faint mt-1 text-[12px]">{t('hub.picturesHint', { dir })}</p>}
      {/* One row for the engine, because a set without it draws nothing (STORE.md §7.5).
          The version is the archive's own and the accelerator is read from the unpacked
          folder's libraries, so a hand download reads here the same way. */}
      {engine !== null && (
        <div className="card mt-2 px-3 py-2">
          <div className="flex items-start gap-2">
            <div className="min-w-0 flex-1">
              <p className="text-[12px] font-medium">{t('hub.sdEngine.title')}</p>
              <p className="faint mt-1 text-[11px]">
                {engine.installed
                  ? t(engineSentence(engine), {
                      build: engine.build,
                      accelerator: engine.accelerator,
                    })
                  : t('hub.sdEngine.why')}
              </p>
              {release?.newer === true && (
                <p className="faint mt-1 text-[11px]">
                  {t('hub.sdEngine.newer', { latest: release.latest })}
                </p>
              )}
              {release !== null && release.error !== '' && (
                <p className="faint mt-1 text-[11px]">{t('hub.sdEngine.newerUnknown')}</p>
              )}
              {engine.unsupported !== '' && (
                <p className="faint mt-1 text-[11px]">
                  {t('hub.sdEngine.unsupported', { platform: engine.unsupported })}
                </p>
              )}
              {/* The sentence above names the way out, and this is it: a platform this app has
                  no archive for still has the release page. */}
              {engine.unsupported !== '' && engine.releasePage !== '' && (
                <button
                  type="button"
                  className="btn btn-sm mt-1"
                  onClick={() => void App.OpenExternal(engine.releasePage)}
                >
                  {t('settings.images.cliBuildOpen')}
                </button>
              )}
              {engine.error !== '' && <p className="mt-1 text-[11px]">{engine.error}</p>}
              {offeredVersion !== '' && (
                <p className="faint mt-1 text-[11px]">
                  {t('hub.sdEngine.installOwn', { version: offeredVersion })}
                </p>
              )}
            </div>
            {latest !== '' ? (
              <button
                type="button"
                className="btn btn-sm shrink-0"
                disabled={engine.busy}
                onClick={() => void installLatest()}
              >
                {engine.busy
                  ? tDynamic('hub.state.downloading')
                  : t('hub.sdEngine.installNewer', { latest })}
              </button>
            ) : installOffered ? (
              <button
                type="button"
                className="btn btn-sm shrink-0"
                disabled={engine.busy}
                onClick={() => void installEngine()}
              >
                {engine.busy ? tDynamic('hub.state.downloading') : t('hub.sdEngine.install')}
              </button>
            ) : null}
          </div>
          {engine.staleFolders > 0 && (
            <div className="mt-2 flex flex-wrap items-center gap-2">
              <span className="faint text-[11px]">
                {t('hub.sdEngine.stale', {
                  count: String(engine.staleFolders),
                  size: formatBytes(engine.staleBytes),
                })}
              </span>
              <button
                type="button"
                className="btn btn-sm"
                disabled={engine.busy}
                onClick={() => void removeStale()}
              >
                {t('hub.sdEngine.staleRemove')}
              </button>
            </div>
          )}
          {engine.busy && (
            <div className="mt-2 flex items-center gap-2">
              <div
                className="h-1 min-w-0 flex-1 overflow-hidden rounded-full"
                style={{ background: 'var(--surface-3)' }}
                role="progressbar"
                aria-valuemin={0}
                aria-valuemax={100}
                aria-valuenow={
                  engine.total > 0 ? Math.round((engine.done / engine.total) * 100) : 0
                }
              >
                <div
                  className="h-full transition-[width] duration-300"
                  style={{
                    width: `${engine.total > 0 ? Math.min(100, Math.round((engine.done / engine.total) * 100)) : 0}%`,
                    background: 'var(--accent)',
                  }}
                />
              </div>
              <span className="faint shrink-0 text-[11px]">
                {t('hub.progress', {
                  done: formatBytes(engine.done),
                  size: engine.total > 0 ? formatBytes(engine.total) : '?',
                })}
              </span>
            </div>
          )}
        </div>
      )}
      {busy && <p className="faint mt-2 text-[12px]">{t('common.loading')}</p>}
      {!busy && sets.length === 0 && (
        <p className="faint mt-2 text-[12px]">{t('hub.pictureEmpty')}</p>
      )}
      <ul className="mt-2 space-y-1">
        {sets.map((set) => {
          // A set with a part in the queue is already downloading: a second Install would
          // only find the same rows again, so the button waits for the parts to settle.
          const setMoving = set.files.some((file) => {
            const row = rowsByFile.get(fileKey(file))
            return row !== undefined && (row.state === 'downloading' || row.state === 'queued')
          })
          return (
            <li key={set.id} className="card px-3 py-2">
              <div className="flex items-start gap-2">
                <div className="min-w-0 flex-1">
                  <div className="flex flex-wrap items-baseline gap-2">
                    <span className="text-[12px] font-medium">{set.name}</span>
                    <span className="faint text-[11px]">{formatBytes(set.size)}</span>
                    <span className="faint text-[11px]">
                      {t(placementKeys[set.placement] ?? 'hub.picturePlacement.unchecked')}
                    </span>
                  </div>
                  <p className="faint mt-1 text-[11px]">{t(set.why as MessageKey)}</p>
                  {/* How the set draws, from the profile the bridge resolved for its
                      diffusion file: the numbers a row will really use, rather than a
                      promise that it has "a profile". Only an installed set shows it —
                      a part that is not on disk answers from its file name alone. A step
                      count nobody printed is left out, and a checkpoint set has no line. */}
                  {set.installed && set.profile.name !== '' && (
                    <p className="faint mt-1 text-[11px]">
                      {t(
                        set.profile.steps > 0
                          ? 'hub.pictureProfileSteps'
                          : 'hub.pictureProfile',
                        {
                          name: set.profile.name,
                          steps: set.profile.steps,
                          cfg: set.profile.cfg.toFixed(1),
                          sampler: set.profile.sampler,
                        },
                      )}
                    </p>
                  )}
                  {/* The parts, one line each: what the role is and which file it is. The
                      role is the settings field the file becomes, so a row that names it is
                      telling the user what "Use for drawing" will fill in. A part with a
                      queue row shows that row's state, its bar and its three controls, so
                      an 18 GB set is not a silent busy row. */}
                  <ul className="mt-1 space-y-1">
                    {set.files.map((file) => {
                      // An installed set has nothing in flight, and the queue keeps a finished
                      // row until the app restarts: drawing it here would put "done" beside
                      // a set whose button already says it is done.
                      const row = set.installed ? undefined : rowsByFile.get(fileKey(file))
                      const running =
                        row !== undefined &&
                        (row.state === 'downloading' || row.state === 'queued')
                      const resumable =
                        row !== undefined && (row.state === 'paused' || row.state === 'failed')
                      const percent =
                        row !== undefined && row.size > 0
                          ? Math.min(100, Math.round((row.done / row.size) * 100))
                          : 0
                      return (
                        <li key={fileKey(file)} className="text-[11px]">
                          <div className="flex flex-wrap items-baseline gap-2">
                            <span className="badge shrink-0">
                              {roleKeys[file.role] ? t(roleKeys[file.role]) : file.role}
                            </span>
                            <span
                              className="mono min-w-0 flex-1 truncate"
                              title={`${file.repo}/${file.path}`}
                            >
                              {file.name}
                            </span>
                            <span className="faint shrink-0">{formatBytes(file.size)}</span>
                            {row !== undefined && (
                              <span className={`badge shrink-0 ${hubStateBadge(row.state)}`}>
                                {tDynamic(`hub.state.${row.state}`)}
                              </span>
                            )}
                            {row !== undefined && (running || resumable) && (
                              <span className="flex shrink-0 items-center gap-1">
                                <button
                                  type="button"
                                  className="btn btn-sm"
                                  disabled={queue.busyRow === row.id}
                                  onClick={() => void queue.control(running ? 'pause' : 'resume', row.id)}
                                >
                                  {running ? t('hub.pause') : t('hub.resume')}
                                </button>
                                <button
                                  type="button"
                                  className="btn btn-sm btn-ghost"
                                  disabled={queue.busyRow === row.id}
                                  title={t('hub.cancelHint')}
                                  onClick={() => void queue.control('cancel', row.id)}
                                >
                                  {t('hub.cancel')}
                                </button>
                              </span>
                            )}
                          </div>
                          {/* Nothing has arrived for a part that is still queued, and a bar at
                              zero would be a second way of saying so. A paused part keeps
                              the bytes it holds, so its line stays. */}
                          {row !== undefined && row.done > 0 && (
                            <div className="mt-1 flex items-center gap-2">
                              {running && (
                                <div
                                  className="h-1 min-w-0 flex-1 overflow-hidden rounded-full"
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
                              <span className="faint shrink-0">
                                {t('hub.progress', {
                                  done: formatBytes(row.done),
                                  size: row.size > 0 ? formatBytes(row.size) : '?',
                                })}
                              </span>
                            </div>
                          )}
                          {row !== undefined && row.error !== '' && (
                            <p
                              className="mt-1 whitespace-pre-wrap break-words"
                              style={{ color: 'var(--danger)' }}
                            >
                              {row.error}
                            </p>
                          )}
                        </li>
                      )
                    })}
                  </ul>
                </div>
                <div className="flex shrink-0 flex-col items-end gap-1">
                  {set.installed ? (
                    <>
                      <button
                        type="button"
                        className="btn btn-sm btn-primary"
                        disabled={rowBusy !== ''}
                        onClick={() => void applySet(set)}
                      >
                        {t('hub.pictureUse')}
                      </button>
                      {confirm === set.id ? (
                        <div className="flex items-center gap-1">
                          <button
                            type="button"
                            className="btn btn-sm"
                            disabled={rowBusy !== ''}
                            title={t('hub.uninstallConfirm', { size: formatBytes(set.size) })}
                            onClick={() => void uninstall(set)}
                          >
                            {t('hub.uninstallConfirm', { size: formatBytes(set.size) })}
                          </button>
                          <button type="button" className="btn btn-sm" onClick={() => setConfirm('')}>
                            {t('common.cancel')}
                          </button>
                        </div>
                      ) : (
                        <button
                          type="button"
                          className="btn btn-sm"
                          disabled={rowBusy !== ''}
                          onClick={() => void uninstall(set)}
                        >
                          {t('hub.uninstall')}
                        </button>
                      )}
                    </>
                  ) : (
                    <button
                      type="button"
                      className="btn btn-sm"
                      // A part behind a licence gate needs the token the header holds: the
                      // row resolves without one, and the download does not. A set already
                      // downloading keeps its button out of reach until the parts settle.
                      disabled={
                        rowBusy !== '' || setMoving || (set.needsAccess && !tokenSet)
                      }
                      title={set.needsAccess && !tokenSet ? t('hub.needsToken') : undefined}
                      onClick={() => void install(set)}
                    >
                      {t('hub.install')}
                    </button>
                  )}
                </div>
              </div>
            </li>
          )
        })}
      </ul>
    </section>
  )
}
