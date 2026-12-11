import { useCallback, useEffect, useRef, useState } from 'react'
import { App, formatBytes, type hub } from '../../lib/api'
import type { MessageKey } from '../../lib/i18n'
import { errText, useStore } from '../../store'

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
 * The picture shelf of the model store (documentation/STORE.md §7.5): curated image sets,
 * each a diffusion model with the VAE and text encoder it needs.
 *
 * It is its own component because a set answers a different question from a chat model —
 * several files, from two or three repositories, that only draw once they are written into
 * the image settings — and because the store's browser was long enough already. It owns its
 * reading of the shelf for the same reason the queue is a hook: the state belongs to what
 * shows it.
 *
 * A part is downloaded with `StartHubDownload` like any other file; a set's files are one
 * click, and the queue is per file, so pausing one shard of a set is the same gesture as
 * pausing a chat model.
 */
export function StorePictures({
  onInstalled,
  tokenSet,
}: {
  onInstalled: () => Promise<void>
  /**
   * Whether a Hugging Face token is stored, owned by the store header beside this shelf:
   * one read, one answer, and a row that needs a token follows it. A set does not read
   * the secret store itself, because two reads would disagree the first time either changed.
   */
  tokenSet: boolean
}) {
  const t = useStore((s) => s.t)
  const pending = useStore((s) => s.hubPending)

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

  // A download this shelf started settles outside it — the queue is the engine's — so the
  // poll that takes the count from something to nothing is the one that reads the disks
  // again. Same rule as the shelf beside it.
  const lastPending = useRef(0)
  useEffect(() => {
    const before = lastPending.current
    lastPending.current = pending
    if (before === 0 || pending > 0) return
    void load()
  }, [pending, load])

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
      await App.ApplyHubImageSet(set.id)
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

  return (
    <section className="border-b px-4 py-3" style={{ borderColor: 'var(--border)' }}>
      <h2 className="text-[13px] font-semibold">{t('hub.picturesHeading')}</h2>
      {dir !== '' && <p className="faint mt-1 text-[12px]">{t('hub.picturesHint', { dir })}</p>}
      {busy && <p className="faint mt-2 text-[12px]">{t('common.loading')}</p>}
      {!busy && sets.length === 0 && (
        <p className="faint mt-2 text-[12px]">{t('hub.pictureEmpty')}</p>
      )}
      <ul className="mt-2 space-y-1">
        {sets.map((set) => (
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
                {/* The parts, one line each: what the role is and which file it is. The
                    role is the settings field the file becomes, so a row that names it is
                    telling the user what "Use for drawing" will fill in. */}
                <ul className="mt-1 space-y-0.5">
                  {set.files.map((file) => (
                    <li
                      key={`${file.repo}/${file.path}`}
                      className="flex items-baseline gap-2 text-[11px]"
                    >
                      <span className="badge shrink-0">
                        {roleKeys[file.role] ? t(roleKeys[file.role]) : file.role}
                      </span>
                      <span className="mono truncate" title={`${file.repo}/${file.path}`}>
                        {file.name}
                      </span>
                      <span className="faint shrink-0">{formatBytes(file.size)}</span>
                    </li>
                  ))}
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
                    // row resolves without one, and the download does not.
                    disabled={rowBusy !== '' || (set.needsAccess && !tokenSet)}
                    title={set.needsAccess && !tokenSet ? t('hub.needsToken') : undefined}
                    onClick={() => void install(set)}
                  >
                    {t('hub.install')}
                  </button>
                )}
              </div>
            </div>
          </li>
        ))}
      </ul>
    </section>
  )
}
