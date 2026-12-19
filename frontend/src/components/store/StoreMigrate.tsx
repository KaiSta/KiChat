import { useCallback, useEffect, useState } from 'react'
import { App, formatBytes, type hub } from '../../lib/api'
import type { MessageKey } from '../../lib/i18n'
import { errText, useStore } from '../../store'

/** The LM Studio folder a row came from, named the same way the backend settings panel names it. */
const folderKeys: Record<string, MessageKey> = {
  'lmstudio-configured': 'settings.managed.folderLmStudioConfigured',
  lmstudio: 'settings.managed.folderLmStudio',
  'lmstudio-legacy': 'settings.managed.folderLmStudioLegacy',
}

/**
 * The store's Migrate tab: models already installed in LM Studio, with Migrate and Delete
 * per model. Migrate moves the complete set into the store's models folder, where the
 * existing folder scan and chat picker already treat it as installed — no download and
 * no settings change. Delete removes the LM Studio copy and asks once, like Uninstall.
 */
export function StoreMigrate({ onMigrated }: { onMigrated: () => Promise<void> }) {
  const t = useStore((s) => s.t)

  const [models, setModels] = useState<hub.LMStudioModel[]>([])
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState<{ path: string; kind: 'migrate' | 'delete' } | null>(null)
  const [confirmDelete, setConfirmDelete] = useState('')

  const load = useCallback(async () => {
    try {
      setModels(await App.HubLMStudioModels())
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    void load()
  }, [load])

  const migrate = async (model: hub.LMStudioModel) => {
    setConfirmDelete('')
    setBusy({ path: model.path, kind: 'migrate' })
    try {
      await App.HubMigrateLMStudioModel(model.path)
      useStore.getState().toast('info', t('hub.migrated', { name: model.name }))
      await load()
      await onMigrated()
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    } finally {
      setBusy(null)
    }
  }

  const remove = async (model: hub.LMStudioModel) => {
    if (confirmDelete !== model.path) {
      setConfirmDelete(model.path)
      return
    }
    setConfirmDelete('')
    setBusy({ path: model.path, kind: 'delete' })
    try {
      await App.HubDeleteLMStudioModel(model.path)
      useStore.getState().toast('info', t('hub.migrateDeleted', { name: model.name }))
      await load()
    } catch (err) {
      useStore.getState().toast('error', errText(err))
    } finally {
      setBusy(null)
    }
  }

  const folderLabel = (kind: string, path: string) => {
    const key = folderKeys[kind]
    return key ? t(key) : path
  }

  return (
    <section className="border-b px-4 py-3" style={{ borderColor: 'var(--border)' }}>
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <h2 className="text-[13px] font-semibold">{t('hub.migrateHeading')}</h2>
        {models.length > 0 && (
          <span className="faint text-[11px]">
            {t('hub.migrateTotal', {
              count: models.length,
              size: formatBytes(models.reduce((n, model) => n + model.size, 0)),
            })}
          </span>
        )}
      </div>
      <p className="faint mt-1 text-[12px]">{t('hub.migrateHint')}</p>
      {loading && <p className="faint mt-2 text-[12px]">{t('common.loading')}</p>}
      {!loading && models.length === 0 && (
        <p className="faint mt-2 text-[12px]">{t('hub.migrateEmpty')}</p>
      )}
      <ul className="mt-2 space-y-1">
        {models.map((model) => (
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
                <span>·</span>
                <span className="truncate" title={model.folder}>
                  {folderLabel(model.kind, model.folder)}
                </span>
              </div>
            </div>
            <div className="flex shrink-0 items-center gap-1">
              <button
                type="button"
                className="btn btn-sm btn-primary"
                disabled={busy !== null}
                onClick={() => void migrate(model)}
              >
                {busy !== null && busy.path === model.path && busy.kind === 'migrate'
                  ? t('hub.migrating')
                  : t('hub.migrate')}
              </button>
              {confirmDelete === model.path ? (
                <>
                  <button
                    type="button"
                    className="btn btn-sm"
                    disabled={busy !== null}
                    title={t('hub.migrateDeleteConfirm', { size: formatBytes(model.size) })}
                    onClick={() => void remove(model)}
                  >
                    {t('hub.migrateDeleteConfirm', { size: formatBytes(model.size) })}
                  </button>
                  <button
                    type="button"
                    className="btn btn-sm"
                    disabled={busy !== null}
                    onClick={() => setConfirmDelete('')}
                  >
                    {t('common.cancel')}
                  </button>
                </>
              ) : (
                <button
                  type="button"
                  className="btn btn-sm"
                  disabled={busy !== null}
                  onClick={() => void remove(model)}
                >
                  {t('common.delete')}
                </button>
              )}
            </div>
          </li>
        ))}
      </ul>
    </section>
  )
}
