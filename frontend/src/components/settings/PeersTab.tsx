import { useEffect, useState } from 'react'
import { App, type config } from '../../lib/api'
import { errText, useStore } from '../../store'
import { Field, Section } from './shared'

type PeerStatus = Awaited<ReturnType<typeof App.GetPeerStatus>>
type Discovered = Awaited<ReturnType<typeof App.DiscoverPeers>>[number]
type Remote = Awaited<ReturnType<typeof App.ProbePeer>>

/**
 * The sharing switch and its two audiences.
 *
 * Everything that changes *this* instance's configuration is a draft field saved
 * by the panel's Save button, like the other tabs. Everything that *happens* — a
 * code minted, a guest revoked, a peer discovered, a pairing completed — is an
 * immediate call, because none of it is a setting and one of them is a credential
 * that must not sit in a draft.
 */
export function PeersTab({
  draft,
  patch,
}: {
  draft: config.Settings
  patch: (c: Partial<config.Settings>) => void
}) {
  const t = useStore((s) => s.t)
  const models = useStore((s) => s.models)
  const toast = useStore((s) => s.toast)
  // A blob written before this section existed has no `peer`, and the harness
  // fixture is one of those. Rendering from a filled default is what keeps the tab
  // usable before the first save.
  const peer = draft.peer ?? { enabled: false, name: '', id: '', port: 9977, shared: [], guests: [] }
  const shared = peer.shared ?? []

  const [status, setStatus] = useState<PeerStatus | null>(null)
  const [busy, setBusy] = useState(false)
  const [found, setFound] = useState<Discovered[]>([])
  const [address, setAddress] = useState('')
  const [code, setCode] = useState('')
  const [probe, setProbe] = useState<Remote | null>(null)

  const reload = async () => {
    try {
      setStatus(await App.GetPeerStatus())
    } catch (err) {
      toast('error', errText(err))
    }
  }

  useEffect(() => {
    void reload()
  }, [])

  const act = async (work: () => Promise<void>) => {
    setBusy(true)
    try {
      await work()
    } catch (err) {
      toast('error', errText(err))
    } finally {
      setBusy(false)
    }
  }

  const toggleShared = (ref: string, on: boolean) => {
    const next = on ? [...shared, ref] : shared.filter((item) => item !== ref)
    patch({ peer: { ...peer, shared: next } })
  }

  const pairingLive = Boolean(status?.pairingCode)

  return (
    <div className="space-y-4">
      <Section title={t('settings.peers')} hint={t('settings.peerHint')}>
        <label className="mb-3 flex items-center gap-2 text-[13px]">
          <input
            type="checkbox"
            checked={peer.enabled}
            onChange={(e) => patch({ peer: { ...peer, enabled: e.target.checked } })}
          />
          {t('settings.peerEnable')}
        </label>
        <Field label={t('settings.peerName')} hint={t('settings.peerNameHint')}>
          <input
            className="input"
            value={peer.name}
            placeholder={status?.name ?? ''}
            onChange={(e) => patch({ peer: { ...peer, name: e.target.value } })}
          />
        </Field>
        <Field label={t('settings.peerPort')}>
          <input
            className="input"
            type="number"
            min={1}
            max={65535}
            value={peer.port || 9977}
            onChange={(e) => patch({ peer: { ...peer, port: Number(e.target.value) || 0 } })}
          />
        </Field>

        {status && !status.running && peer.enabled && (
          // Say why rather than showing an empty list: a listener that could not
          // bind a port is the failure a user can act on, and the switch alone
          // would look like it worked.
          <p className="mb-3 text-[11px]" style={{ color: 'var(--danger)' }}>
            {status.error || t('settings.peerNotRunning')}
          </p>
        )}

        {status && status.running && (
          <div className="mb-3 space-y-1 text-[12px]">
            <div>
              <span className="faint">{t('settings.peerAddresses')}: </span>
              <span className="font-mono">{status.addresses.join(' · ') || '—'}</span>
            </div>
            <div>
              <span className="faint">{t('settings.peerFingerprint')}: </span>
              <span className="font-mono break-all">{status.fingerprint}</span>
            </div>
            <p className="faint text-[11px]">{t('settings.peerFingerprintHint')}</p>
          </div>
        )}

        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            className="btn btn-sm"
            disabled={busy || !status?.running}
            onClick={() => void act(async () => setStatus(await App.BeginPeerPairing()))}
          >
            {t('settings.peerNewCode')}
          </button>
          {pairingLive && status && (
            <span className="font-mono text-[22px] tracking-[0.3em]">{status.pairingCode}</span>
          )}
        </div>
        <p className="faint mt-2 text-[11px]">{t('settings.peerCodeHint')}</p>
        {pairingLive && status?.pairingExpiresAt ? (
          <p className="faint text-[11px]">
            {t('settings.peerCodeExpires')} {new Date(status.pairingExpiresAt * 1000).toLocaleTimeString()}
          </p>
        ) : null}
      </Section>

      <Section title={t('settings.peerShared')}>
        {models.length === 0 && <p className="faint text-[12px]">{t('settings.peerSharedEmpty')}</p>}
        <div className="space-y-1">
          {models.map((model) => {
            const ref = `${model.backend}/${model.id}`
            			const listed = status?.shared.find((row) => row.ref === ref)
			// The host's own listing decides once the row is in it; the catalogue is
			// only the fallback for a model the panel read before the status arrived.
			const loaded = listed ? listed.loaded : model.state === 'loaded'
            return (
              <label key={ref} className="flex items-center gap-2 text-[12px]">
                <input
                  type="checkbox"
                  checked={shared.includes(ref)}
                  onChange={(e) => toggleShared(ref, e.target.checked)}
                />
                <span className="truncate">{model.id}</span>
                <span className="faint">{model.backend}</span>
                <span className="faint ml-auto">
                  {model.contextLimit > 0 ? `${model.contextLimit} ctx` : ''}
                  {!loaded ? ` · ${t('settings.peerNotLoaded')}` : ''}
                  {listed && !listed.available ? ` · ${t('settings.peerUnavailable')}` : ''}
                </span>
              </label>
            )
          })}
        </div>
        {shared.length === 0 && models.length > 0 && (
          <p className="faint mt-2 text-[11px]">{t('settings.peerSharedEmpty')}</p>
        )}
      </Section>

      <Section title={t('settings.peerGuests')}>
        {(status?.guests.length ?? 0) === 0 ? (
          <p className="faint text-[12px]">{t('settings.peerGuestsEmpty')}</p>
        ) : (
          <div className="space-y-1">
            {status?.guests.map((guest) => (
              <div key={guest.id} className="flex items-center gap-2 text-[12px]">
                <span className="truncate">{guest.name || guest.id}</span>
                <span className="faint">
                  {guest.createdAt ? new Date(guest.createdAt * 1000).toLocaleDateString() : ''}
                </span>
                <button
                  type="button"
                  className="btn btn-sm btn-ghost ml-auto"
                  disabled={busy}
                  onClick={() =>
                    void act(async () => {
                      await App.RevokePeerGuest(guest.id)
                      await reload()
                    })
                  }
                >
                  {t('settings.peerRevoke')}
                </button>
              </div>
            ))}
          </div>
        )}
      </Section>

      <Section title={t('settings.peerJoin')} hint={t('settings.peerJoinHint')}>
        <div className="flex flex-wrap items-end gap-2">
          <Field label={t('settings.peerAddress')}>
            <input
              className="input"
              placeholder="192.168.1.20"
              value={address}
              onChange={(e) => {
                setAddress(e.target.value)
                setProbe(null)
              }}
            />
          </Field>
          <button
            type="button"
            className="btn btn-sm mb-3"
            disabled={busy || address.trim() === ''}
            onClick={() => void act(async () => setProbe(await App.ProbePeer(address)))}
          >
            {t('settings.peerCheck')}
          </button>
        </div>

        {probe && (
          <div className="mb-3 space-y-1 text-[12px]">
            <div>
              <span className="faint">{probe.name || probe.id}</span>
              <span className="faint"> · {probe.version}</span>
            </div>
            <p>{t('settings.peerConfirm')}</p>
            <p className="font-mono break-all">{probe.fingerprint}</p>
            <div className="flex flex-wrap items-end gap-2">
              <Field label={t('settings.peerCode')}>
                <input
                  className="input font-mono"
                  value={code}
                  inputMode="numeric"
                  onChange={(e) => setCode(e.target.value)}
                />
              </Field>
              <button
                type="button"
                className="btn btn-sm btn-primary mb-3"
                disabled={busy || code.trim() === ''}
                onClick={() =>
                  void act(async () => {
                    const next = await App.PairPeer(address, code, probe.fingerprint)
                    setStatus(next)
                    setCode('')
                    setProbe(null)
                    setAddress('')
                    					toast('info', t('settings.peerPaired'))
                  })
                }
              >
                {t('settings.peerPair')}
              </button>
            </div>
          </div>
        )}

        <div className="flex items-center gap-2">
          <button
            type="button"
            className="btn btn-sm"
            disabled={busy}
            onClick={() => void act(async () => setFound(await App.DiscoverPeers()))}
          >
            {t('settings.peerSearch')}
          </button>
          <span className="faint text-[11px]">{t('settings.peerDiscovered')}</span>
        </div>
        {found.length === 0 ? (
          <p className="faint mt-1 text-[11px]">{t('settings.peerNoneFound')}</p>
        ) : (
          <div className="mt-1 space-y-1">
            {found.map((item) => (
              <button
                key={item.address}
                type="button"
                className="flex w-full items-center gap-2 text-left text-[12px]"
                onClick={() => {
                  setAddress(item.address.replace(/^https?:\/\//, ''))
                  setProbe(null)
                }}
              >
                <span className="truncate">{item.name || item.id}</span>
                <span className="faint ml-auto font-mono">{item.address}</span>
              </button>
            ))}
          </div>
        )}
      </Section>
    </div>
  )
}
