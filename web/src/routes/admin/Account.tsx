import { useState } from 'react'

import {
  fetchDevices,
  fetchPasskeys,
  formatInstant,
  mintInvitation,
  revokePasskey,
  signOutEverywhere,
  type Device,
  type Invitation,
  type Passkey,
} from '../../lib/admin'
import { ErrorNote } from '../../components/Layout'
import {
  disablePush,
  enablePush,
  fetchPushSettings,
  pushEnabledHere,
  pushSupported,
} from '../../lib/push'
import { useConsole, useConsoleAsync } from './Console'
import { Arriving, Button, Card, ConfirmButton, Field, Input, Screen, Section, report } from './ui'

/**
 * The phones that can open the console, and the phones currently in it.
 *
 * Two lists rather than one, because they are two different questions and the
 * answers come apart in exactly the case that matters: a handset that has gone
 * missing is a session to end *and* a key to strike off, and the owner needs to
 * see both to be sure they have done both.
 */
export function Account() {
  const { identity, refresh, leave } = useConsole()

  const passkeys = useConsoleAsync(fetchPasskeys, [])
  const devices = useConsoleAsync(fetchDevices, [])
  // Removing a phone ends its sessions too, so both lists are asked again.
  const reload = () => {
    passkeys.reload()
    devices.reload()
  }

  return (
    // Named as its tab is, and built from the console's own pieces rather
    // than a private copy of them.
    <Screen
      title="Phones"
      subtitle={`Which phones can open the console, and which are signed in now. Signed in as ${identity.name}.`}
    >

      <Section title="Phones that can sign in">
        <Arriving what="your phones" answer={passkeys} />
        {passkeys.data?.map((passkey) => (
          <PasskeyRow
            key={passkey.id}
            passkey={passkey}
            onChanged={reload}
            onSignedOut={refresh}
          />
        ))}
      </Section>

      <InvitePanel onSignedOut={refresh} />

      <NotificationsPanel />

      <Section title="Signed in now">
        <Arriving what="your sessions" answer={devices} />
        {devices.data?.map((device) => (
          <DeviceRow key={`${device.passkeyId ?? 'revoked'}:${device.signedInAt}`} device={device} />
        ))}

        {devices.data && devices.data.length > 0 && (
          <SignOutEverywhere onSignedOut={refresh} onDone={leave} />
        )}
      </Section>
    </Screen>
  )
}

function PasskeyRow({
  passkey,
  onChanged,
  onSignedOut,
}: {
  passkey: Passkey
  onChanged: () => void
  onSignedOut: () => void
}) {
  const [working, setWorking] = useState(false)
  const [error, setError] = useState<Error | null>(null)

  async function remove() {
    setWorking(true)
    setError(null)
    try {
      await revokePasskey(passkey.id)
    } catch (err) {
      // Removing the only passkey answers 409 with a sentence explaining that
      // it would leave a console nobody can open. It is the server's to word,
      // and it is already the right words.
      report(err, onSignedOut, setError)
      setWorking(false)
    } finally {
      // After a failure too: the phone may be gone and only the answer lost.
      onChanged()
    }
  }

  return (
    <Card>
      <div>
        <p className="font-medium">{passkey.label}</p>
        <p className="text-sm text-neutral-600">
          Added {formatInstant(passkey.createdAt)}
          {passkey.lastUsedAt
            ? ` · last used ${formatInstant(passkey.lastUsedAt)}`
            : ' · not used yet'}
        </p>
      </div>

      {error && <ErrorNote error={error} />}

      <ConfirmButton
        confirm={`Yes, remove ${passkey.label}`}
        consequence="This signs that phone out as well, immediately."
        working={working}
        workingLabel="Removing…"
        onConfirm={remove}
      >
        Remove this phone
      </ConfirmButton>
    </Card>
  )
}

/**
 * Minting the invitation that adds the second phone.
 *
 * The link is shown here and sent by the owner, rather than emailed by the
 * server: it is a permanent way into the console, and the person minting it is
 * the one who knows which handset is about to be handed it.
 */
function InvitePanel({ onSignedOut }: { onSignedOut: () => void }) {
  const [label, setLabel] = useState('')
  const [working, setWorking] = useState(false)
  const [error, setError] = useState<Error | null>(null)
  const [invitation, setInvitation] = useState<Invitation | null>(null)

  async function submit() {
    setWorking(true)
    setError(null)
    try {
      setInvitation(await mintInvitation(label.trim()))
    } catch (err) {
      report(err, onSignedOut, setError)
    } finally {
      setWorking(false)
    }
  }

  return (
    <Section title="Add a phone">
      <Card>
        {invitation ? (
          <>
            <div>
              <p className="font-medium">Invitation for {invitation.label}</p>
              <p className="text-sm text-neutral-600">
                Open this on the new phone. It works once and expires at{' '}
                {formatInstant(invitation.expiresAt)}.
              </p>
            </div>

            {/*
              Readable and selectable rather than a link to tap: this page is
              open on the phone that minted it, and the address belongs on the
              other one.
            */}
            <Input
              readOnly
              aria-label="The invitation link"
              value={invitation.url}
              onFocus={(e) => e.currentTarget.select()}
              className="w-full bg-neutral-50 font-mono sm:text-xs"
            />

            <div className="flex flex-col gap-2 sm:flex-row">
              <CopyButton text={invitation.url} />
              <Button onClick={() => setInvitation(null)}>Done</Button>
            </div>
          </>
        ) : (
          <>
            <p className="text-sm text-neutral-600">
              Makes a link that lets one more phone sign in. It works once, but whoever opens it can
              sign in from then on, so pass it on as carefully as you would a key.
            </p>

            {error && <ErrorNote error={error} />}

            <Field label="Whose phone is it?">
              <Input
                value={label}
                onChange={(e) => setLabel(e.target.value)}
                placeholder="New phone"
              />
            </Field>

            <Button kind="primary" onClick={submit} disabled={working}>
              {working ? 'Creating…' : 'Create an invitation'}
            </Button>
          </>
        )}
      </Card>
    </Section>
  )
}

/**
 * Best effort, and never the only way to get the link.
 *
 * navigator.clipboard needs a secure context and the owner's permission, so it
 * fails on plain HTTP and in some browsers — which is why the address is in a
 * selectable field above this whatever happens here.
 */
function CopyButton({ text }: { text: string }) {
  const [copied, setCopied] = useState(false)

  return (
    <Button
      onClick={() => {
        navigator.clipboard?.writeText(text).then(
          () => setCopied(true),
          () => setCopied(false),
        )
      }}
    >
      {copied ? 'Copied' : 'Copy the link'}
    </Button>
  )
}

function DeviceRow({ device }: { device: Device }) {
  return (
    <Card>
      <div>
        <p className="font-medium">
          {device.label}
          {device.current && (
            <span className="ml-2 rounded-full bg-neutral-100 px-2 py-0.5 text-xs font-medium text-neutral-700">
              This phone
            </span>
          )}
        </p>
        <p className="text-sm text-neutral-600">
          Signed in {formatInstant(device.signedInAt)} · last used{' '}
          {formatInstant(device.lastSeenAt)}
        </p>
        {/*
          The browser's own description of itself. Ugly, and the only thing that
          tells two identically-labelled sessions apart, so it is shown as it
          came rather than guessed at.
        */}
        <p className="mt-1 text-xs break-words text-neutral-500">{device.userAgent}</p>
      </div>
    </Card>
  )
}

/**
 * The button for a phone that went missing with the console open on it.
 *
 * It leaves every passkey alone, so the owner signs straight back in on the
 * phone they still have — which is also why it ends this session too, and says
 * so before it does.
 */
function SignOutEverywhere({
  onSignedOut,
  onDone,
}: {
  onSignedOut: () => void
  onDone: () => void
}) {
  const [working, setWorking] = useState(false)
  const [error, setError] = useState<Error | null>(null)

  async function submit() {
    setWorking(true)
    setError(null)
    try {
      await signOutEverywhere()
      onDone()
    } catch (err) {
      report(err, onSignedOut, setError)
      setWorking(false)
    }
  }

  return (
    <>
      {error && <ErrorNote error={error} />}
      <ConfirmButton
        confirm="Yes, sign out everywhere"
        consequence="This signs out every phone, this one included. Your phones can still sign straight back in."
        keep="Cancel"
        working={working}
        workingLabel="Signing out…"
        onConfirm={submit}
      >
        Sign out every phone
      </ConfirmButton>
    </>
  )
}

/**
 * Notifications on this handset.
 *
 * On the phones screen rather than in settings because that is what it is about:
 * a subscription belongs to the browser in your hand, not to the inn, and the
 * question "is this phone going to buzz" is asked in the same breath as "can
 * this phone sign in".
 *
 * The switch reports on *this* browser and the count reports on all of them,
 * which is the pair worth showing. A handset that was cleared or reinstalled
 * stops receiving without saying so, and an owner who can see "2 phones" when
 * they know there are three has learned something.
 */
function NotificationsPanel() {
  const { refresh } = useConsole()
  const settings = useConsoleAsync(fetchPushSettings, [])
  const here = useConsoleAsync(pushEnabledHere, [])

  const [working, setWorking] = useState(false)
  const [error, setError] = useState<Error | null>(null)

  const supported = pushSupported()

  async function toggle() {
    setWorking(true)
    setError(null)
    try {
      if (here.data) {
        await disablePush()
      } else {
        await enablePush(settings.data?.publicKey ?? '', 'This phone')
      }
      settings.reload()
      here.reload()
    } catch (err) {
      report(err, refresh, setError)
    } finally {
      setWorking(false)
    }
  }

  return (
    <Section title="Notifications">
      <Card>
        <div className="flex flex-col gap-1">
          <span className="font-medium">A booking or a message reaches this phone</span>
          <span className="text-sm text-neutral-600">
            Arrives whether or not the console is open. It says who and when, and nothing else;
            tapping it opens the booking.
          </span>
        </div>

        {settings.error && <ErrorNote error={settings.error} onAgain={settings.reload} />}
        {error && <ErrorNote error={error} />}

        {/*
          Three ways this cannot work, and each says which one rather than
          offering a switch that fails. A browser too old for the Push API, a
          deployment with no VAPID keys, and a permission the owner has already
          denied — the last of which the browser will never re-prompt for, so
          the message has to send them to site settings.
        */}
        {!supported ? (
          <p className="text-sm text-neutral-600">
            This browser cannot receive notifications. On a phone, open the console in Chrome or
            Samsung Internet.
          </p>
        ) : settings.data && !settings.data.configured ? (
          <p className="text-sm text-neutral-600">
            Notifications are not switched on for this website yet. Whoever looks after the website
            can turn them on.
          </p>
        ) : (
          <div className="flex flex-wrap items-center gap-3">
            {/* Turning them on needs the server's key. Pressed before it had
                arrived, this said the server had none. */}
            <Button
              onClick={toggle}
              disabled={working || here.loading || (!here.data && !settings.data)}
            >
              {working
                ? 'Just a moment…'
                : here.data
                  ? 'Turn off on this phone'
                  : 'Turn on for this phone'}
            </Button>

            {settings.data && (
              <span className="text-sm text-neutral-600">
                {settings.data.subscribers === 0
                  ? 'No phones are receiving notifications.'
                  : `${settings.data.subscribers} ${
                      settings.data.subscribers === 1 ? 'phone is' : 'phones are'
                    } receiving them.`}
              </span>
            )}
          </div>
        )}
      </Card>
    </Section>
  )
}
