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

import 'platform.dart';
import 'session.dart';
import 'wake.dart';

const _channelId = 'messages';
const _channelName = 'Messages';

final class LocalNotifier implements Notifier {
  LocalNotifier._(this._plugin);

  final FlutterLocalNotificationsPlugin _plugin;

  static Future<LocalNotifier> open() async {
    final plugin = FlutterLocalNotificationsPlugin();
    await plugin.initialize(settings: const InitializationSettings(android: AndroidInitializationSettings('@mipmap/ic_launcher')));
    return LocalNotifier._(plugin);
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

/// One wake at a time: two in a burst would sync the same pages and post the
/// same notification.
Future<void> _last = Future.value();

/// What Android runs for a wake while the app is not in the foreground, in an
/// isolate of its own that shares nothing with the UI's.
@pragma('vm:entry-point')
Future<void> catenaryWake(RemoteMessage message) {
  if (message.data['type'] != 'wake') return Future.value();
  return _last = _last.then((_) async {
    const logger = DebugLogger();
    try {
      await runWake(directory: await supportDirectory(), notifier: await LocalNotifier.open(), logger: logger);
    } on Object catch (e) {
      // The type only: an exception's message can carry what it was sent.
      logger.warn('wake failed', {'error': '${e.runtimeType}'});
    }
  });
}

/// Keeps the server told where to wake the signed-in device, and marks what
/// has been seen when the app leaves the foreground.
final class DevicePush {
  StreamSubscription<String>? _tokens;
  void Function()? _lifecycle;

  /// Null where there is no push: not Android, or no Firebase configuration
  /// in this build.
  static Future<DevicePush?> init() async {
    if (!Platform.isAndroid) return null;
    try {
      await Firebase.initializeApp();
      FirebaseMessaging.onBackgroundMessage(catenaryWake);
    } on Object {
      return null;
    }
    return DevicePush();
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
      if (await session.push.register(token) == PushRegistered.done) await (await LocalNotifier.open()).requestPermission();
    } on Object catch (e) {
      // No Play services, or offline. The next launch registers.
      const DebugLogger().warn('push registration failed', {'error': '${e.runtimeType}'});
    }
  }
}
