// Catenary — the Flutter client's entrypoint.
//
// The app is two full-screen panes, the rail and the thread, as the narrow
// canvas has it. On an enrolled device they read the store
// (store/app_store.dart): the journal and the outbox, projected. The YOU tab
// opens the account and its devices (account.dart); a long press on it opens
// the token and state specimens, which is how a design change is looked at on
// a device.
//
// A DEVICE THAT IS NOT ENROLLED SHOWS THE ENROLLMENT SCREEN (enroll.dart), and
// nothing else. One that could not open what it keeps shows the failed-start
// screen (start_failed.dart), and is never mistaken for one that is not
// enrolled. The fixtures (fixtures.dart) are what the panes read only when
// the app is built without a store, which is how the canvas is looked at in a
// test.

import 'dart:async';
import 'dart:io' show Platform;

import 'package:flutter/foundation.dart' show kReleaseMode;
import 'package:flutter/material.dart';

import 'account.dart';
import 'enroll.dart';
import 'fixtures.dart';
import 'new_conversation.dart';
import 'rail.dart';
import 'specimen.dart';
import 'start_failed.dart';
import 'store/app_store.dart';
import 'store/connection.dart';
import 'store/conversation.dart';
import 'store/enrollment.dart';
import 'store/platform.dart';
import 'theme.dart';
import 'thread.dart';
import 'widgets/picture.dart';

/// The store is opened and started before the first frame: it reads two local
/// files, and what the first frame shows depends on whether this device is
/// enrolled. A FRAME IS ALWAYS DRAWN. A database that will not open, or a
/// directory the platform cannot name, is the failed-start screen
/// (start_failed.dart) and not an uncaught error with the launch screen left
/// up (CANT-222).
Future<void> main() async {
  WidgetsFlutterBinding.ensureInitialized();
  runApp(await bootApp(deviceStore));
}

/// What `main` runs: the app over the store [open] builds, started. [open] is
/// a parameter so that a test can pass one that throws.
Future<Widget> bootApp(Future<AppStore> Function() open) async {
  final (store, unopened) = await _open(open);
  return DeviceApp(open: open, store: store, unopened: unopened);
}

/// Opens and starts a store. A store that opened and could not start is still
/// the store: it holds its own `startFailure`. One that could not be opened
/// at all is the second value.
Future<(AppStore?, StartFailure?)> _open(Future<AppStore> Function() open) async {
  final AppStore store;
  try {
    store = await open();
  } on Object catch (e) {
    return (null, StartFailure('${e.runtimeType}'));
  }
  await store.start();
  return (store, null);
}

/// The app on a device: [CatenaryApp] over a store, or over the fact that
/// none could be opened, with TRY AGAIN opening one.
class DeviceApp extends StatefulWidget {
  const DeviceApp({super.key, required this.open, this.store, this.unopened, this.initialMode = ThemeMode.system});

  final Future<AppStore> Function() open;
  final AppStore? store;
  final StartFailure? unopened;
  final ThemeMode initialMode;

  @override
  State<DeviceApp> createState() => _DeviceAppState();
}

class _DeviceAppState extends State<DeviceApp> {
  late AppStore? _store = widget.store;
  late StartFailure? _unopened = widget.unopened;

  Future<void> _retry() async {
    final (store, unopened) = await _open(widget.open);
    if (!mounted) {
      store?.dispose();
      return;
    }
    setState(() {
      _store = store;
      _unopened = unopened;
    });
  }

  @override
  Widget build(BuildContext context) =>
      CatenaryApp(initialMode: widget.initialMode, store: _store, unopened: _unopened, onRetryOpen: _retry);
}

class CatenaryApp extends StatefulWidget {
  const CatenaryApp({
    super.key,
    this.initialMode = ThemeMode.system,
    this.clock = DateTime.now,
    this.store,
    this.unopened,
    this.onRetryOpen,
  });

  /// Dark is primary. `system` follows the device, which is what ships; a
  /// test names the theme it wants.
  final ThemeMode initialMode;

  /// What time it is. Every stamp on screen is relative to this, so a test
  /// moves it rather than editing fixtures.
  final DateTime Function() clock;

  /// What the panes read, already started. With one that found no enrollment
  /// the first screen is the enrollment screen; without one, the panes read
  /// the fixtures.
  final AppStore? store;

  /// Set when no store could be opened at all: the failed-start screen, and
  /// nothing else. [onRetryOpen] is its TRY AGAIN.
  final StartFailure? unopened;
  final Future<void> Function()? onRetryOpen;

  @override
  State<CatenaryApp> createState() => _CatenaryAppState();
}

class _CatenaryAppState extends State<CatenaryApp> {
  late ThemeMode _mode = widget.initialMode;

  @override
  Widget build(BuildContext context) {
    return MaterialApp(
      title: 'Catenary',
      debugShowCheckedModeBanner: false,
      theme: catenaryTheme(Brightness.light),
      darkTheme: catenaryTheme(Brightness.dark),
      themeMode: _mode,
      // A theme change is a swap between two fixed tables (tokens.dart).
      themeAnimationDuration: Duration.zero,
      home: widget.unopened != null
          ? StartFailedScreen(
              cause: StartFailedCause.directory,
              name: widget.unopened!.name,
              onRetry: widget.onRetryOpen ?? () async {},
            )
          : _Shell(clock: widget.clock, mode: _mode, onMode: (m) => setState(() => _mode = m), store: widget.store),
    );
  }
}

class _Shell extends StatefulWidget {
  const _Shell({required this.clock, required this.mode, required this.onMode, required this.store});

  final DateTime Function() clock;
  final ThemeMode mode;
  final ValueChanged<ThemeMode> onMode;
  final AppStore? store;

  @override
  State<_Shell> createState() => _ShellState();
}

class _ShellState extends State<_Shell> with WidgetsBindingObserver {
  late DateTime _now = widget.clock();
  late final List<ConversationView> _fixtures = fixtureConversations(_now);
  /// The conversation last opened: its row carries the accent bar, on screen
  /// or left.
  String? _openId;

  /// Whether that conversation's thread route is still up. Once it is not, the
  /// row counts its unread like any other.
  var _threadUp = false;

  /// Which open this is, so that a route popped to make way for another does
  /// not record "none open" over the new one.
  var _opens = 0;

  /// The thread has been popped and its visit not yet ended: it ends once the
  /// thread has left the screen, so the rule does not vanish from under the
  /// pop's own animation.
  var _leaveOwed = false;
  Timer? _minute;

  /// The conversation a cold start reopens (CANT-370), drawn in the shell's
  /// own place for the FIRST FRAME so the rail never flashes, and then pushed
  /// as a route over the rail so Back reaches it. Null once it is pushed, and
  /// whenever there was nothing to reopen.
  String? _restoring;

  // THE BANNER'S TWO ACTIONS ARE SEAMS HERE. Both are handed to the rail and
  // to every thread, which pass them to the banner: RETRY dials now
  // (`AppStore.retryNow`) and RE-ENROLL shows the enrollment screen (`_reenroll`).
  VoidCallback? get _onRetry => widget.store?.retryNow;
  VoidCallback? get _onReenroll => _reenroll;

  /// RE-ENROLL: the enrollment screen over everything, with the stored address
  /// shown and not editable. A success pops back to the first route, which
  /// the store's new session has by then redrawn.
  void _reenroll() {
    final store = widget.store;
    if (store == null) return;
    // Read once: the store lets go of its session while it re-enrolls, and
    // the form must go on showing the address it was opened for.
    final address = store.address;
    Navigator.of(context).push(MaterialPageRoute<void>(
      builder: (ctx) => EnrollScreen(
        deviceName: defaultDeviceName(Platform.operatingSystem),
        lockedAddress: address,
        onCancel: () => Navigator.of(ctx).pop(),
        onSubmit: (_, token, name) async {
          final outcome = await store.reenroll(token: token, deviceName: name, release: kReleaseMode);
          if (outcome is Enrolled && ctx.mounted) Navigator.of(ctx).popUntil((r) => r.isFirst);
          return outcome;
        },
      ),
    ));
  }

  @override
  void initState() {
    super.initState();
    // A stamp is relative to now, so the rail is rebuilt as now moves: 23:59's
    // clock is a weekday a minute later.
    _minute = Timer.periodic(const Duration(minutes: 1), (_) => setState(() => _now = widget.clock()));
    final store = widget.store;
    WidgetsBinding.instance.addObserver(this);
    // After the frame: a store that is told may tell its listeners at once.
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) _reportFront(WidgetsBinding.instance.lifecycleState);
    });
    store?.addListener(_openRequested);
    if (store != null && store.startFailure == null && store.enrolled) {
      _restoring = store.takeRestore();
      if (_restoring != null) {
        _openId = _restoring;
        WidgetsBinding.instance.addPostFrameCallback((_) => _finishRestore(store));
      }
    }
  }

  /// The second frame of a restore: the thread becomes a route, pushed with
  /// no transition (it is already what is on screen), over the rail.
  void _finishRestore(AppStore store) {
    final id = _restoring;
    if (!mounted || id == null) return;
    final c = store.conversation(id);
    setState(() => _restoring = null);
    if (c != null) {
      _openThread(store, c, restored: true);
    } else {
      _openId = null;
    }
  }

  /// A tapped notification (CANT-53): whatever is over the rail is left and
  /// the conversation is opened, at the thread's usual place, the newest
  /// message with the "N NEW" rule above what is unread.
  void _openRequested() {
    final store = widget.store;
    if (!mounted || store == null || !store.enrolled || _restoring != null) return;
    final id = store.takeRequested();
    final c = id == null ? null : store.conversation(id);
    if (c == null) return;
    Navigator.of(context).popUntil((r) => r.isFirst);
    _openThread(store, c);
  }

  /// Only `resumed` is in front: with the shade down or in the app switcher
  /// (`inactive`) nothing is being read.
  @override
  void didChangeAppLifecycleState(AppLifecycleState state) => _reportFront(state);

  void _reportFront(AppLifecycleState? state) => widget.store?.setFront(state == AppLifecycleState.resumed);

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    widget.store?.removeListener(_openRequested);
    _minute?.cancel();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final store = widget.store;
    if (store == null) return _fixtureRail(context);
    return ListenableBuilder(
      listenable: store,
      builder: (context, _) {
        // Asked first: a device whose stores will not open has no session
        // either, and must not be shown the enrollment form.
        final failure = store.startFailure;
        if (failure != null) {
          return StartFailedScreen(
            cause: failure.wipeOwed ? StartFailedCause.wipeOwed : StartFailedCause.stores,
            name: failure.name,
            onRetry: store.start,
          );
        }
        if (!store.enrolled) return _enrollScreen(store);
        final restoring = _restoring == null ? null : store.conversation(_restoring!);
        if (restoring != null) return _thread(store, restoring);
        return _storeRail(context, store);
      },
    );
  }

  /// The first screen of a device that is not enrolled: nothing else is shown
  /// until it has a credential.
  Widget _enrollScreen(AppStore store) => EnrollScreen(
        deviceName: defaultDeviceName(Platform.operatingSystem),
        onSubmit: (address, token, name) => store.enroll(typedAddress: address, token: token, deviceName: name, release: kReleaseMode),
      );

  Widget _storeRail(BuildContext context, AppStore store) {
    return RailScreen(
      conversations: store.conversations,
      now: _now,
      connection: store.connection,
      myInitials: store.myInitials,
      openId: _openId,
      threadLeft: !_threadUp,
      onRetry: _onRetry,
      onReenroll: _onReenroll,
      onOpen: (c) => _openThread(store, c),
      onYou: () => _openAccount(store),
      onYouHeld: _openSpecimens,
      onNew: () => _startConversation(context, store),
    );
  }

  /// The account screen over the rail (CANT-398). Signing this device out
  /// goes back to the rail and on to the enrollment screen, as the web client
  /// goes to its login form.
  void _openAccount(AppStore store) {
    final devices = store.accountDevices();
    if (devices == null) return;
    Navigator.of(context).push(MaterialPageRoute<void>(
      builder: (ctx) => AccountScreen(
        devices: devices,
        store: store,
        owner: () => (name: store.myName, initials: store.myInitials, connection: store.connection),
        clock: widget.clock,
        onRetry: _onRetry,
        onReenroll: _onReenroll,
        onSignedOut: () {
          Navigator.of(ctx).popUntil((r) => r.isFirst);
          _reenroll();
        },
      ),
    ));
  }

  /// Opens [c] over the rail and records it as open, so a cold start comes
  /// back to it; Back to the rail records none open. [restored] is the
  /// cold-start push, which has no transition in.
  void _openThread(AppStore store, ConversationView c, {bool restored = false}) {
    if (_leaveOwed) {
      _leaveOwed = false;
      store.leaveThread();
    }
    setState(() {
      _openId = c.id;
      _threadUp = true;
    });
    final open = ++_opens;
    store.rememberOpen(c.id);
    store.openThread(c.id);
    Widget builder(BuildContext _) => _thread(store, c, open: open);
    final route = restored ? _RestoredRoute<void>(builder: builder) : MaterialPageRoute<void>(builder: builder);
    Navigator.of(context).push(route).then((_) {
      if (open != _opens || !mounted) return;
      _leaveOwed = true;
      setState(() => _threadUp = false);
      store.setThreadShown(false);
      store.rememberOpen(null);
    });
    route.completed.then((_) {
      if (open != _opens || !_leaveOwed) return;
      _leaveOwed = false;
      store.leaveThread();
    });
  }

  // The thread is its own route, so it listens for itself. A conversation the
  // journal has since dropped keeps what was on screen when it was opened.
  // [open] is which open this is: only the newest reports what is on screen,
  // and a cold start's first frame, which is no open at all, reports nothing.
  Widget _thread(AppStore store, ConversationView c, {int? open}) => ListenableBuilder(
        listenable: store,
        builder: (_, _) => Pictures(
          source: store.pictureSource,
          child: ThreadScreen(
            conversation: store.conversation(c.id) ?? c,
            connection: store.connection,
            onShown: open == null
                ? null
                : (shown) {
                    if (open == _opens) store.setThreadShown(shown);
                  },
            onVisible: open == null
                ? null
                : (ids) {
                    if (open == _opens) store.setVisible(ids);
                  },
            onRetry: _onRetry,
            onReenroll: _onReenroll,
            onSend: (text) => store.send(c.id, text),
            // Offered only while the outbox would take a file (its own predicate).
            onPickImage: store.canAttach ? store.pickImage : null,
            onPasteImages: store.canAttach ? store.pasteImages : null,
            onDiscardPicked: store.releaseStaged,
            onSendPicked: (text, image) => store.send(c.id, text, image: image),
            // The held link chip and the card on the sent message (CANT-363).
            onPreviewLink: store.previewLink,
            onSendLinked: (text, preview) => store.send(c.id, text, link: preview),
            onSendPickedLinked: (text, image, preview) => store.send(c.id, text, image: image, link: preview),
            // REC is drawn disabled while the voice gate is off (store/voice.dart).
            onStartRecording: store.canRecord ? store.startRecording : null,
            onCancelRecording: store.cancelRecording,
            onSendRecording: () => store.sendRecording(c.id),
            onRetryMessage: store.retry,
            onDiscardMessage: store.discard,
          ),
        ),
      );

  /// The new-conversation flow over the rail: the roster, a direct or a room,
  /// and on success the thread the journal now holds. A conversation the
  /// journal has not caught up with yet is not opened: the screen closes and
  /// the rail gets it when `/sync` serves it.
  void _startConversation(BuildContext context, AppStore store) {
    final nav = Navigator.of(context);
    nav.push(MaterialPageRoute<void>(
      builder: (ctx) => NewConversationScreen(
        loadRoster: store.roster,
        onDirect: (p) => store.startDirect(p.handle),
        onGroup: (name, people, requestId) => store.startGroup(name, [for (final p in people) p.handle], requestId: requestId),
        onDone: (id, held) {
          nav.pop();
          final c = store.conversation(id);
          if (held && c != null && mounted) _openThread(store, c);
        },
      ),
    ));
  }

  Widget _fixtureRail(BuildContext context) {
    return RailScreen(
      conversations: _fixtures,
      now: _now,
      connection: const ConnectionView.live(),
      myInitials: 'HB',
      openId: _openId,
      onOpen: (c) {
        setState(() => _openId = c.id);
        Navigator.of(context).push(MaterialPageRoute<void>(
          builder: (_) => ThreadScreen(conversation: c, connection: const ConnectionView.live()),
        ));
      },
      onYou: _openSpecimens,
    );
  }

  void _openSpecimens() => Navigator.of(context).push(MaterialPageRoute<void>(
        builder: (context) => SpecimenScreen(mode: widget.mode, onMode: widget.onMode),
      ));
}

/// The thread a cold start reopens: already on screen when it is pushed, so it
/// comes in with no transition, and leaves with the usual one.
class _RestoredRoute<T> extends MaterialPageRoute<T> {
  _RestoredRoute({required super.builder});

  @override
  Duration get transitionDuration => Duration.zero;

  @override
  Duration get reverseTransitionDuration => const Duration(milliseconds: 300);
}
