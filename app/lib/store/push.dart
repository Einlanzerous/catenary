// The platform half of push (CANT-51, CANT-52): Firebase for the wake, the
// system's notifications for what it finds. ANDROID ONLY, and only in a build
// that carries `google-services.json`; anywhere else `initPush` answers null
// and nothing here runs.

import 'dart:async';
import 'dart:io' show Platform;

import 'package:catenary_client/catenary_client.dart';
import 'package:firebase_core/firebase_core.dart';
import 'package:firebase_messaging/firebase_messaging.dart';
import 'package:flutter_local_notifications/flutter_local_notifications.dart';

import 'app_store.dart';
import 'platform.dart';
import 'session.dart';
import 'wake.dart';

const _channelId = 'messages';
const _channelName = 'Messages';

final class LocalNotifier implements Notifier {
  LocalNotifier._(this._plugin);

  final FlutterLocalNotificationsPlugin _plugin;

  /// [onTap] is given the conversation of a notification tapped while this
  /// isolate is running. Only the UI isolate passes one.
  static Future<LocalNotifier> open({void Function(String conversationId)? onTap}) async {
    final plugin = FlutterLocalNotificationsPlugin();
    await plugin.initialize(
      settings: const InitializationSettings(android: AndroidInitializationSettings('@mipmap/ic_launcher')),
      onDidReceiveNotificationResponse: onTap == null
          ? null
          : (r) {
              final id = r.payload;
              if (id != null) onTap(id);
            },
    );
    return LocalNotifier._(plugin);
  }

  /// The conversation whose notification started the app, or null.
  Future<String?> launchedFrom() async {
    final launch = await _plugin.getNotificationAppLaunchDetails();
    return (launch?.didNotificationLaunchApp ?? false) ? launch!.notificationResponse?.payload : null;
  }

  Future<bool> requestPermission() async =>
      await _plugin.resolvePlatformSpecificImplementation<AndroidFlutterLocalNotificationsPlugin>()?.requestNotificationsPermission() ?? false;

  /// One notification per conversation: the tag is the conversation.
  @override
  Future<void> show(Notice notice) => _plugin.show(
        id: 0,
        title: notice.title,
        body: notice.body,
        payload: notice.conversationId,
        notificationDetails: NotificationDetails(
          android: AndroidNotificationDetails(
            _channelId,
            _channelName,
            importance: Importance.high,
            priority: Priority.high,
            category: AndroidNotificationCategory.message,
            tag: notice.conversationId,
          ),
        ),
      );

  @override
  Future<void> cancel(String conversationId) => _plugin.cancel(id: 0, tag: conversationId);
}

/// One catch-up at a time: two in a burst would sync the same pages and post
/// the same notification.
Future<void> _last = Future.value();

/// The one send of queued messages running in this isolate (CANT-411). It is
/// not part of [_last], so a later wake's notification does not wait on it.
Future<void>? _draining;

/// What Android runs for a wake while the app is not in the foreground, in an
/// isolate of its own that shares nothing with the UI's. Should it run with
/// the app open all the same, both halves stand aside (CANT-412).
@pragma('vm:entry-point')
Future<void> catenaryWake(RemoteMessage message) {
  if (message.data['type'] != 'wake') return Future.value();
  const logger = DebugLogger();
  Future<void> attempt(String what, Future<void> Function(String directory) run) async {
    try {
      await run(await supportDirectory());
    } on Object catch (e) {
      // The type only: an exception's message can carry what it was sent.
      logger.warn('$what failed', {'error': '${e.runtimeType}'});
    }
  }

  _last = _last.then((_) => attempt('wake', (dir) async => runWake(directory: dir, notifier: await LocalNotifier.open(), logger: logger)));
  return _last.then((_) => _draining ??= attempt('wake send', (dir) => drainOutbox(directory: dir, logger: logger)).whenComplete(() {
        _draining = null;
      }));
}

/// Keeps the server told where to wake the signed-in device, and marks what
/// has been seen when the app leaves the foreground.
final class DevicePush {
  DevicePush._(this._notifier);

  // ONE per UI isolate: initializing the plugin again would drop the tap
  // callback.
  final LocalNotifier _notifier;
  StreamSubscription<String>? _tokens;
  void Function()? _lifecycle;

  /// Null where there is no push: not Android, or no Firebase configuration
  /// in this build.
  static Future<DevicePush?> init(AppStore store) async {
    if (!Platform.isAndroid) return null;
    try {
      await Firebase.initializeApp();
      FirebaseMessaging.onBackgroundMessage(catenaryWake);
      final notifier = await LocalNotifier.open(onTap: store.requestOpen);
      final launched = await notifier.launchedFrom();
      if (launched != null) store.requestOpen(launched);
      store.onOpened = (id) => unawaited(notifier.cancel(id));
      // Read while the app runs, here or elsewhere (CANT-456).
      store.onRead = (id) => unawaited(notifier.cancel(id));
      final push = DevicePush._(notifier);
      store.onSession = (session, seams) => unawaited(push.attach(session, seams));
      // A wake with the app open comes here and not to [catenaryWake]: no
      // notification, the app fetches (CANT-412).
      FirebaseMessaging.onMessage.listen((m) {
        if (m.data['type'] == 'wake') store.catchUp();
      });
      return push;
    } on Object {
      return null;
    }
  }

  /// Called for each session that starts. The previous one is let go first.
  Future<void> attach(Session session, SessionSeams seams) async {
    await _tokens?.cancel();
    _lifecycle?.call();
    final userId = session.credential.userId;
    _lifecycle = seams.lifecycle.subscribe((e) {
      if (e == LifecycleEvent.hidden) markSeen(seams.directory, userId, session.journal.snapshot().messages);
    });
    try {
      final messaging = FirebaseMessaging.instance;
      _tokens = messaging.onTokenRefresh.listen((t) => unawaited(session.push.register(t)));
      final token = await messaging.getToken();
      if (token == null) return;
      // Permission is asked for only where the server would send a wake.
      if (await session.push.register(token) == PushRegistered.done) await _notifier.requestPermission();
    } on Object catch (e) {
      // No Play services, or offline. The next launch registers.
      const DebugLogger().warn('push registration failed', {'error': '${e.runtimeType}'});
    }
  }
}
