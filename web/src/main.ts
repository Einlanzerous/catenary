import { createApp } from 'vue'
import App from './App.vue'
import { credentialStore, onEnrolled, readDevices, reportDevice } from './account'
import { checkForNewDevices, clearDeviceNotice, createReadyEdge } from './device-notice'
import { describeBrowser } from './devices'
import { restartAfterEnrollment } from './enrolled'
import { endSession, liveTransport, openAccount, setTheme, startSession, state } from './store'
import { IdbJournal, stripEdgeParam, type Journal } from './transport'
import './styles/base.css'

// A page the edge's sign-in sent back carries `?edge=` (CANT-400).
stripEdgeParam()

// Dark is primary; light is derived. Honour an explicit OS preference, but
// default to dark rather than to whatever the machine happens to say.
if (window.matchMedia('(prefers-color-scheme: light)').matches) {
  setTheme('light')
} else {
  setTheme(state.theme)
}

createApp(App).mount('#app')

// THE COMPOSITION ROOT FOR THE LIVE SESSION (CANT-39). Same origin: the Go
// binary serves the API beside this app, and `vite dev` proxies it there
// (vite.config.ts), so the WebSocket door's origin check holds either way.
// A device with no credential starts no transport and lands on the login
// form; a login or a re-enrollment restarts the session over the new pair.
// The conversation opened first is chosen once the first records land —
// `showProjection` in store.ts.
//
// ONE DURABLE JOURNAL FOR THE TAB'S LIFE (CANT-169), so a reload resumes from
// the cursor it stored rather than bootstrapping. Where IndexedDB will not
// open at all, the transport's own in-memory journal is used and nothing
// claims otherwise; a journal that opens and then fails a write says so in
// the banner (`journalError`) and does not fall back.
const journal: Promise<Journal | undefined> = IdbJournal.open().catch((e: unknown) => {
  console.warn('catenary: the durable journal would not open; this visit keeps its records in memory', e)
  return undefined
})

// THE NEW-DEVICE NOTICE (CANT-430): the list is read at launch and on each
// reconnect (both a session becoming ready) and on foreground. Silent when it
// fails; the next of those asks again.
const checkDevices = () =>
  void checkForNewDevices({
    held: async () => (await credentialStore()).read(),
    read: readDevices,
  }).catch((e: unknown) => console.warn('catenary: could not check for new devices', e))
document.addEventListener('visibilitychange', () => {
  if (document.visibilityState === 'visible') checkDevices()
})
let unwatchReady = () => {}

const start = async () => {
  const store = await credentialStore()
  const started = await startSession({ baseUrl: location.origin, store, journal: await journal })
  // THE DEVICE SAYS WHAT IT IS, once per start (CANT-396): at launch and again
  // after an enrollment, so a browser or release change reaches the row. Fire
  // and forget: nobody asked for it, so a failure is a console line and never
  // a screen (the row stays a dash), and it never delays or fails the start.
  if (started) {
    const transport = liveTransport()
    if (transport) {
      const onStatus = createReadyEdge(checkDevices)
      unwatchReady()
      unwatchReady = transport.subscribe(onStatus)
      onStatus(transport.status())
    }
    void store
      .read()
      .then((held) =>
        held
          ? reportDevice({ baseUrl: location.origin, store }, held.deviceId, {
              kind: 'web',
              ...(describeBrowser(navigator.userAgent) ? { client: describeBrowser(navigator.userAgent) as string } : {}),
            })
          : false,
      )
      .catch((e: unknown) => console.warn('catenary: the device could not report itself', e))
  }
  return started
}

// A NEW ENROLLMENT STARTS FROM AN EMPTY JOURNAL. The pair just written is a
// new device, possibly another person's, and a resume cursor is a position in
// the log as the PREVIOUS credential's account could see it: resuming from it
// would skip everything below it that this account can see and that one
// could not. One bootstrap is the price; a wipe never touches the credential.
onEnrolled(() => {
  clearDeviceNotice()
  void restartAfterEnrollment({ endSession, journal: () => journal, start })
})

void start().then(
  (started) => {
    // Not started AND nothing else started one meanwhile: a login that
    // overtook this read has already left the account view where it wants.
    if (!started && !liveTransport()) openAccount()
  },
  (e: unknown) => {
    // The credential store would not open. The login form is still the
    // honest screen — a blank app says nothing at all.
    console.error('catenary: could not read this device\'s credential', e)
    openAccount()
  },
)
