// The live session: the twin of `startSession` in web/src/store.ts. It reads
// the stored address and the stored credential, and either says this device is
// not enrolled or builds what a signed-in device runs on — a refreshing
// credential, a transport over the SQLite journal, and the outbox — and starts
// it.
//
// RULING 2 → THE UI ISOLATE. All of it lives where the widgets do. Nothing
// outside lib/store/ imports `package:catenary_client`
// (test/store_boundary_test.dart), so a later move to a background isolate
// changes the store and no widget.
//
// A JOURNAL IS ONE ACCOUNT'S (CANT-230). Before a transport is built the
// journal is claimed for the held credential's account: its own is left as it
// is, another account's is wiped, and one from before there was an owner is
// adopted. This is the only place the credential and the journal meet.
//
// NOT ENROLLED STARTS NOTHING. With no `server` file, or no stored credential,
// no transport is constructed and no socket opens (CANT-152's rule in the web
// client): the caller's cue to show the enrollment screen. The address is read
// first, so a device that never enrolled opens no database at all.
//
// THE PLATFORM SEAMS are [SessionSeams]: the directory, the lifecycle signals,
// and optionally the HTTP and socket implementations and the logger. The clock
// and the random source are the package's defaults. store/platform.dart builds
// the shipped ones (path_provider, connectivity_plus, the widget binding), and
// a test passes a temporary directory and a `ManualLifecycle`.

import 'package:catenary_client/catenary_client.dart';

import 'address.dart';
import 'devices.dart';
import 'picture_cache.dart';
import 'pictures.dart';

/// `catenary.db` holds the journal and, in its own table, the credential;
/// `catenary-outbox.db` is the outbox's alone, beside it and not in it
/// (docs/decisions/cant-42-dart-client.md).
const journalFileName = 'catenary.db';
const outboxFileName = 'catenary-outbox.db';

/// Builds the transport. The default is the package's; a test passes one that
/// records the call, which is how "constructs no transport" is asserted.
typedef TransportFactory = Transport Function(TransportConfig cfg);

final class SessionSeams {
  const SessionSeams({
    required this.directory,
    required this.lifecycle,
    this.fetch,
    this.uploadFetch,
    this.connect,
    this.logger,
    this.transportFactory = createTransport,
    this.onScreen = _onScreen,
    this.selfReport,
    this.cacheDirectory,
    this.mediaFetch,
    this.forgetDecoded = _forgetNothing,
  });

  static void _forgetNothing() {}

  static bool _onScreen() => true;

  /// Where `catenary.db`, `catenary-outbox.db`, the lock files and `server`
  /// live: the application-support directory on a device.
  final String directory;

  /// `online`/`offline` from the network, `visible`/`hidden` from the app's
  /// own lifecycle.
  final Lifecycle lifecycle;

  /// Default: `ioHttpFetch` and `ioWebSocket`, which run under Flutter.
  final HttpFetch? fetch;

  /// Default: `ioUploadFetch`. Uploads carry bytes, which `HttpFetch` cannot.
  final UploadFetch? uploadFetch;
  final WebSocketConnect? connect;
  final Logger? logger;
  final TransportFactory transportFactory;

  /// Whether the app is on screen now; [lifecycle] reports only the changes.
  /// Default: it is.
  final bool Function() onScreen;

  /// What this install reports about itself once a session is up (CANT-398).
  /// Default: nothing is reported.
  final DeviceSelfReport? selfReport;

  /// The app's cache directory, where fetched pictures are kept (CANT-465).
  /// Null keeps none on disk.
  final String? cacheDirectory;

  /// Default: `ioMediaFetch`.
  final MediaFetch? mediaFetch;

  /// Drops the pictures held decoded in memory: Flutter's image cache on a
  /// device. Called as a session ends.
  final void Function() forgetDecoded;
}

/// What [startSession] found.
sealed class SessionStart {
  const SessionStart();
}

/// No address or no credential. Nothing was constructed.
final class NotEnrolled extends SessionStart {
  const NotEnrolled();
}

final class SessionRunning extends SessionStart {
  const SessionRunning(this.session);

  final Session session;
}

/// A started transport with the stores under it. [end] is idempotent.
final class Session {
  Session._({
    required this.address,
    required this.credential,
    required this.transport,
    required this.outbox,
    required this.journal,
    required this.credentials,
    required this.conversations,
    required this.linkPreviews,
    required this.push,
    required this.devices,
    required this.pictures,
    required this._close,
  });

  /// The origin the credential belongs to.
  final String address;
  final StoredCredential credential;
  final Transport transport;
  final Outbox outbox;
  final SqliteJournal journal;

  /// The credential's store, which `enrollCredential` and `reenrollCredential`
  /// write through: the same file the transport's refreshing credential reads.
  final SqliteCredentialStore credentials;

  /// The REST calls that start a conversation, over the credential the
  /// transport refreshes: one pair, one refresh.
  final ConversationsApi conversations;

  /// `POST /link-previews`, over the same refreshing credential (CANT-363).
  final LinkPreviewApi linkPreviews;

  /// `PUT /push-token`, over the same refreshing credential (CANT-52).
  final PushApi push;

  /// The account's device calls (CANT-397), over the same credential.
  final DevicesApi devices;

  /// Pictures, fetched with the same credential and cached for this
  /// enrollment alone (CANT-465).
  final SessionPictures pictures;
  final void Function() _close;
  var _ended = false;

  /// Stops the transport, detaches the outbox and closes every file. A
  /// terminal transport refuses `start()`, so a new credential gets a new
  /// session and not a restart of this one.
  void end() {
    if (_ended) return;
    _ended = true;
    _close();
  }
}

/// Reads the address and the credential from [seams.directory] and, with both,
/// starts a session. [replacing] is ended first, so the same call is the
/// restart a login or a re-enrollment needs. [onOutbox] is called with the
/// outbox's view on every change to it: the outbox takes its listener when it
/// is opened and at no other time, so the store hands its own in here.
Future<SessionStart> startSession(SessionSeams seams, {Session? replacing, void Function(List<OutboxItem> items)? onOutbox}) async {
  replacing?.end();
  final dir = seams.directory;
  final address = readAddress(dir);
  if (address == null) return const NotEnrolled();

  final credentials = SqliteCredentialStore.open('$dir/$journalFileName');
  final StoredCredential? held;
  try {
    held = await credentials.read();
  } on Object {
    credentials.close();
    rethrow;
  }
  if (held == null) {
    credentials.close();
    return const NotEnrolled();
  }

  final logger = seams.logger ?? const SilentLogger();
  // Whatever opens first is closed again if anything after it throws, so a
  // retry does not find lock files and handles still held.
  final cleanup = <void Function()>[credentials.close];
  void closeAll() {
    for (final c in cleanup.reversed) {
      c();
    }
  }

  final Transport transport;
  final RefreshingCredential refreshing;
  final TransportOutbox adapter;
  final Outbox outbox;
  final SqliteJournal journal;
  final SessionPictures pictures;
  try {
    final locks = SqliteLocks(dir);
    cleanup.add(locks.close);
    journal = SqliteJournal.open('$dir/$journalFileName');
    cleanup.add(journal.close);
    // THE JOURNAL IS CLAIMED BEFORE ANYTHING IS BUILT OVER IT (CANT-230). A
    // re-enrollment writes the pair and then wipes the journal, as two
    // writes; a process killed between them leaves this account's credential
    // over another account's records and cursor. The claim wipes a journal
    // that is someone else's, here, whatever was or was not written before
    // the process died. One that cannot be written throws, and nothing below
    // is constructed.
    await journal.claim(held.userId);
    // The pictures are claimed the same way, by the enrollment (CANT-465): the
    // account AND the device, which a re-enrollment changes.
    final cacheDirectory = seams.cacheDirectory;
    final cache = cacheDirectory == null
        ? null
        : PictureCache.open(picturesDirectory(cacheDirectory), owner: '${held.userId} ${held.deviceId}');
    final outboxStore = SqliteOutboxStore.open('$dir/$outboxFileName');
    cleanup.add(outboxStore.close);
    refreshing = RefreshingCredential(
      baseUrl: address,
      store: credentials,
      lock: locks.call,
      logger: logger,
      fetch: seams.fetch,
    );
    pictures = SessionPictures(MediaFetcher(baseUrl: address, credential: refreshing, fetch: seams.mediaFetch), cache);
    cleanup.add(() {
      pictures.close();
      seams.forgetDecoded();
    });
    transport = seams.transportFactory(TransportConfig(
      baseUrl: address,
      credential: refreshing,
      journal: journal,
      clientVersion: 'catenary-app',
      connect: seams.connect,
      fetch: seams.fetch,
      lifecycle: seams.lifecycle,
      logger: logger,
    ));
    // Attached before the first dial, so the outbox sees the first `ready`
    // rather than reading it late.
    adapter = TransportOutbox(transport, logger);
    cleanup.add(adapter.close);
    outbox = await Outbox.open(
      store: outboxStore,
      transport: adapter,
      accountId: held.userId,
      lock: SqliteDrainLock(locks),
      onChange: onOutbox,
      // THE PASS-THROUGH (CANT-316). Leave this out and everything compiles,
      // and the outbox falls back to the RefusingUploader: every attachment
      // fails with "Attachments can't be sent yet". test/session_test.dart
      // is what fails.
      uploader: HttpUploader(baseUrl: address, credential: refreshing, store: outboxStore, fetch: seams.uploadFetch),
    );
  } on Object {
    closeAll();
    rethrow;
  }
  transport.start();
  return SessionRunning(Session._(
    address: address,
    credential: held,
    transport: transport,
    outbox: outbox,
    journal: journal,
    credentials: credentials,
    conversations: ConversationsApi(baseUrl: address, credential: refreshing, fetch: seams.fetch),
    linkPreviews: LinkPreviewApi(baseUrl: address, credential: refreshing, fetch: seams.fetch),
    push: PushApi(baseUrl: address, credential: refreshing, fetch: seams.fetch),
    devices: DevicesApi(baseUrl: address, credential: refreshing, fetch: seams.fetch),
    pictures: pictures,
    close: () {
      // First, so a download that lands during the teardown keeps nothing.
      pictures.close();
      transport.stop();
      outbox.close();
      closeAll();
    },
  ));
}

/// Opens the credential store beside the journal, for enrollment before there
/// is a session to take it from.
SqliteCredentialStore openCredentialStore(String directory) => SqliteCredentialStore.open('$directory/$journalFileName');
