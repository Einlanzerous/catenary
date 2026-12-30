// CANT-398: the account screen, the device sheet and the rename screen
// (M-ACC-01/02). The widget half drives the screen over a real `DevicesApi`
// with a scripted `HttpFetch`; the store half runs a real session in a
// temporary directory, for the launch self-report and the way in from the rail.

import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:catenary/account.dart';
import 'package:catenary/enroll.dart';
import 'package:catenary/main.dart';
import 'package:catenary/specimen.dart';
import 'package:catenary/store/address.dart';
import 'package:catenary/store/app_store.dart';
import 'package:catenary/store/connection.dart';
import 'package:catenary/store/devices.dart';
import 'package:catenary/store/session.dart';
import 'package:catenary/theme.dart';
import 'package:catenary_client/catenary_client.dart';
import 'package:catenary_wire/catenary_wire.dart' as wire;
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'app_store_test.dart' show credential;
import 'ready_transport.dart';

const thisId = '22222222-2222-4222-8222-222222222222';
const fold = 'd0000002-0000-4000-8000-000000000000';
const pixel = 'd0000003-0000-4000-8000-000000000000';
const gone = 'd0000004-0000-4000-8000-000000000000';

final now = DateTime(2026, 12, 29, 15);

String _iso(DateTime at) => at.toUtc().toIso8601String();

wire.Device device(String id, String name, {wire.DeviceKind? kind, String? client, DateTime? seen, DateTime? revoked}) => wire.Device(
      id: id,
      name: name,
      createdAt: _iso(DateTime(2026, 8, 1)),
      kind: kind,
      client: client,
      lastSeenAt: seen == null ? null : _iso(seen),
      revokedAt: revoked == null ? null : _iso(revoked),
    );

List<wire.Device> threeDevices() => [
      device(thisId, 'This phone', kind: wire.DeviceKind.android, client: 'CATENARY 0.33.0', seen: now),
      device(fold, 'Fold', kind: wire.DeviceKind.android, client: 'CATENARY 0.9', seen: DateTime(2026, 12, 29, 14, 2)),
      device(pixel, 'Old Pixel', seen: now.subtract(const Duration(days: 41))),
    ];

final class _Cred implements CredentialSeam {
  @override
  Future<Credential> current() async => const Credential(userId: 'u', deviceId: thisId, accessToken: 'access');

  @override
  Future<bool> onSyncUnauthorized(Credential presented) async => false;

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

/// `GET /devices` answers what [devices] holds; a mutation answers [mutation],
/// or throws when it is null. Every request is recorded.
final class Server {
  var devices = threeDevices();
  int? listStatus;
  HttpAnswer? Function(HttpExchange x) mutation = (_) => const HttpAnswer(204, '');
  final sent = <String>[];
  final bodies = <String?>[];

  Future<HttpAnswer> fetch(HttpExchange x) async {
    sent.add('${x.method} ${x.url.path}');
    bodies.add(x.body);
    if (x.method == 'GET') {
      final s = listStatus;
      if (s != null) return HttpAnswer(s, s >= 500 ? '' : '{"error":"no"}');
      return HttpAnswer(200, jsonEncode(wire.DeviceListResponse(devices: devices).toJson()));
    }
    final answer = mutation(x);
    if (answer == null) throw const SocketException('lost');
    return answer;
  }

  AccountDevices account() => AccountDevices(DevicesApi(baseUrl: 'https://chat.test', credential: _Cred(), fetch: fetch), thisId);
}

Future<void> pumpScreen(WidgetTester tester, Server server, {VoidCallback? onSignedOut, Brightness brightness = Brightness.dark}) async {
  tester.view.physicalSize = const Size(390, 844);
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  await tester.pumpWidget(MaterialApp(
    theme: catenaryTheme(brightness),
    home: AccountScreen(
      devices: server.account(),
      store: ChangeNotifier(),
      owner: () => (name: 'Hollis Byrne', initials: 'HB', connection: const ConnectionView.live()),
      clock: () => now,
      onSignedOut: onSignedOut,
    ),
  ));
  await tester.pumpAndSettle();
}

Finder row(String id) => find.byKey(ValueKey('device-$id'));

Future<void> tap(WidgetTester tester, Finder f) async {
  await tester.tap(f);
  await tester.pumpAndSettle();
}

String notice(WidgetTester tester) => tester.widget<Text>(find.byKey(const ValueKey('account-notice'))).data!;

void main() {
  group('the list', () {
    testWidgets('header, rows, this device, the stale flag and a dash for what was never reported', (tester) async {
      final server = Server()..devices = [...threeDevices(), device(gone, 'Lost tablet', revoked: DateTime(2026, 11, 3, 9, 5))];
      await pumpScreen(tester, server);
      expect(find.text('Hollis Byrne'), findsOneWidget);
      expect(find.text('HB'), findsOneWidget);
      expect(find.textContaining('@'), findsNothing, reason: 'no handle or domain (ruling 5)');
      expect(find.text('3'), findsOneWidget, reason: 'live devices only');
      expect(find.text('THIS DEVICE'), findsOneWidget);
      expect(find.text('ANDROID · CATENARY 0.33.0 · ACTIVE NOW'), findsOneWidget);
      expect(find.text('ANDROID · CATENARY 0.9 · LAST SEEN 14:02'), findsOneWidget);
      expect(find.textContaining('— · — · LAST SEEN 41 DAYS · UNUSED 30+ DAYS', findRichText: true), findsOneWidget);
      expect(find.textContaining('— · — · REVOKED 3 NOV · 09:05', findRichText: true), findsOneWidget);
      expect(find.text('Revokes the 2 other devices. This one stays signed in.'), findsOneWidget);
      expect(find.textContaining('No other devices'), findsNothing);
      expect(find.byType(FilledButton), findsNothing);
      expect(find.textContaining('Add a device'), findsNothing, reason: 'CANT-432');
      expect(tester.getSize(row(fold)).height, greaterThanOrEqualTo(64));
      await tap(tester, row(gone));
      expect(find.byType(DeviceSheet), findsNothing, reason: 'history opens nothing');
    });

    testWidgets('only this device: one sentence, and no bulk control', (tester) async {
      final server = Server()..devices = [threeDevices().first];
      await pumpScreen(tester, server);
      expect(find.text('No other devices. Anything you sign in on shows up here.'), findsOneWidget);
      expect(find.byKey(const ValueKey('account-sign-out-others')), findsNothing);
    });

    testWidgets('a failed load says nothing changed, with a code only for a refusal, and RETRY reads again', (tester) async {
      final server = Server()..listStatus = 403;
      await pumpScreen(tester, server);
      expect(find.text('Couldn’t load your devices.'), findsOneWidget);
      expect(find.text('The server answered with an error. Nothing was changed.'), findsOneWidget);
      expect(find.text('ACCOUNT · 403'), findsOneWidget);
      server.listStatus = 503;
      await tap(tester, find.byKey(const ValueKey('account-retry')));
      expect(find.text('The server did not answer. Nothing was changed.'), findsOneWidget);
      expect(find.textContaining('ACCOUNT ·'), findsNothing);
      server.listStatus = null;
      await tap(tester, find.byKey(const ValueKey('account-retry')));
      expect(row(fold), findsOneWidget);
    });

    testWidgets('loading is a skeleton, not a spinner', (tester) async {
      tester.view.physicalSize = const Size(390, 844);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final server = Server();
      await tester.pumpWidget(MaterialApp(
        theme: catenaryTheme(Brightness.dark),
        home: AccountScreen(
          devices: server.account(),
          store: ChangeNotifier(),
          owner: () => (name: '', initials: '', connection: const ConnectionView.live()),
          clock: () => now,
        ),
      ));
      await tester.pump(Duration.zero);
      expect(find.byType(CircularProgressIndicator), findsNothing);
      await tester.pumpAndSettle();
      expect(find.byKey(const ValueKey('account-loading')), findsNothing);
    });
  });

  group('the sheet', () {
    testWidgets('revoke re-reads the list and renders that, not the 204', (tester) async {
      final server = Server();
      await pumpScreen(tester, server);
      await tap(tester, row(pixel));
      expect(find.text('It’s signed out at once and has to be enrolled again to come back.'), findsOneWidget);
      // The re-read says something the 204 could not: a device enrolled meanwhile.
      server.mutation = (_) {
        server.devices = [threeDevices()[0], threeDevices()[1], device(gone, 'New laptop')];
        return const HttpAnswer(204, '');
      };
      await tap(tester, find.text('REVOKE THIS DEVICE'));
      expect(server.sent, ['GET /devices', 'POST /devices/$pixel/revoke', 'GET /devices']);
      expect(row(pixel), findsNothing);
      expect(row(gone), findsOneWidget);
      expect(find.byKey(const ValueKey('account-notice')), findsNothing);
    });

    testWidgets('a refusal says nothing was changed, and reads nothing again', (tester) async {
      final server = Server()..mutation = (_) => const HttpAnswer(403, '{"error":"no"}');
      await pumpScreen(tester, server);
      await tap(tester, row(pixel));
      await tap(tester, find.text('REVOKE THIS DEVICE'));
      expect(notice(tester), 'Could not revoke that device. Nothing was changed.');
      expect(server.sent, ['GET /devices', 'POST /devices/$pixel/revoke']);
      expect(row(pixel), findsOneWidget);
    });

    testWidgets('no answer: the outcome is not claimed, and the list is read again', (tester) async {
      final server = Server();
      await pumpScreen(tester, server);
      await tap(tester, row(pixel));
      // The server committed and the answer was lost.
      server.mutation = (_) {
        server.devices = threeDevices()..removeLast();
        return null;
      };
      await tap(tester, find.text('REVOKE THIS DEVICE'));
      expect(notice(tester), 'The server did not answer, so it is not known whether that device was revoked. The list below was read again just now.');
      expect(notice(tester), isNot(contains('Nothing was changed')));
      expect(row(pixel), findsNothing);
    });

    testWidgets('no answer and no re-read: the list is kept and called out of date', (tester) async {
      final server = Server();
      await pumpScreen(tester, server);
      await tap(tester, row(pixel));
      server.mutation = (_) {
        server.listStatus = 503;
        return null;
      };
      await tap(tester, find.text('REVOKE THIS DEVICE'));
      expect(notice(tester), endsWith('The list below may be out of date.'));
      expect(row(pixel), findsOneWidget);
    });

    testWidgets('accepted but unread: says so, and does not edit the list', (tester) async {
      final server = Server();
      await pumpScreen(tester, server);
      await tap(tester, row(pixel));
      server.mutation = (_) {
        server.listStatus = 503;
        return const HttpAnswer(204, '');
      };
      await tap(tester, find.text('REVOKE THIS DEVICE'));
      expect(notice(tester), startsWith('The server accepted that'));
      expect(row(pixel), findsOneWidget);
    });

    testWidgets('sign out everywhere else posts once and re-reads', (tester) async {
      final server = Server();
      await pumpScreen(tester, server);
      server.mutation = (_) {
        server.devices = [threeDevices().first];
        return const HttpAnswer(200, '{"revoked":2}');
      };
      await tap(tester, find.byKey(const ValueKey('account-sign-out-others')));
      expect(server.sent, ['GET /devices', 'POST /devices/revoke-others', 'GET /devices']);
      expect(row(fold), findsNothing);
      expect(find.textContaining('No other devices'), findsOneWidget);
    });

    testWidgets('this device is signed out, not revoked, with no re-read', (tester) async {
      final server = Server();
      var signedOut = 0;
      await pumpScreen(tester, server, onSignedOut: () => signedOut++);
      await tap(tester, row(thisId));
      expect(find.text('REVOKE THIS DEVICE'), findsNothing);
      await tap(tester, find.text('SIGN OUT'));
      expect(server.sent, ['GET /devices', 'POST /devices/$thisId/revoke']);
      expect(signedOut, 1);
    });

    testWidgets('a refused sign out stays, and says nothing was changed', (tester) async {
      final server = Server()..mutation = (_) => const HttpAnswer(403, '{"error":"no"}');
      var signedOut = 0;
      await pumpScreen(tester, server, onSignedOut: () => signedOut++);
      await tap(tester, row(thisId));
      await tap(tester, find.text('SIGN OUT'));
      expect(notice(tester), 'Could not sign this device out. Nothing was changed.');
      expect(signedOut, 0);
    });
  });

  group('rename', () {
    Future<Server> openRename(WidgetTester tester) async {
      final server = Server();
      await pumpScreen(tester, server);
      await tap(tester, row(fold));
      await tap(tester, find.byKey(const ValueKey('sheet-rename')));
      return server;
    }

    String field(WidgetTester tester) => tester.widget<TextField>(find.byKey(const ValueKey('rename-field'))).controller!.text;

    testWidgets('one field prefilled, SAVE patches the trimmed name and the list is re-read', (tester) async {
      final server = await openRename(tester);
      expect(field(tester), 'Fold');
      server.mutation = (_) {
        server.devices = [threeDevices()[0], device(fold, 'Fold 8')];
        return const HttpAnswer(204, '');
      };
      await tester.enterText(find.byKey(const ValueKey('rename-field')), '  Fold 8 ');
      await tester.pump();
      await tap(tester, find.byKey(const ValueKey('rename-save')));
      expect(server.sent, ['GET /devices', 'PATCH /devices/$fold', 'GET /devices']);
      expect(jsonDecode(server.bodies[1]!), {'name': 'Fold 8'});
      expect(find.text('Fold 8'), findsOneWidget);
      expect(find.byType(FilledButton), findsNothing);
    });

    testWidgets('empty and over 128 bytes are not sent; an unchanged name sends nothing', (tester) async {
      final server = await openRename(tester);
      for (final bad in ['   ', 'é' * 65]) {
        await tester.enterText(find.byKey(const ValueKey('rename-field')), bad);
        await tester.pump();
        await tap(tester, find.byKey(const ValueKey('rename-save')));
        expect(find.byType(RenameDeviceScreen), findsOneWidget);
      }
      expect(find.text('That name is too long.'), findsOneWidget);
      await tester.enterText(find.byKey(const ValueKey('rename-field')), 'é' * 64);
      await tester.pump();
      expect(find.text('That name is too long.'), findsNothing);
      await tester.enterText(find.byKey(const ValueKey('rename-field')), 'Fold');
      await tester.pump();
      await tap(tester, find.byKey(const ValueKey('rename-save')));
      expect(server.sent, ['GET /devices']);
    });
  });

  testWidgets('light renders from the light table', (tester) async {
    await pumpScreen(tester, Server(), brightness: Brightness.light);
    await tap(tester, row(pixel));
    expect(find.byType(DeviceSheet), findsOneWidget);
  });

  test('the self-report names this platform and version, and nothing it cannot', () {
    expect(selfReportFor('android', '0.33.0')!.client, 'CATENARY 0.33.0');
    expect(selfReportFor('android', '0.33.0')!.kind, wire.DeviceKind.android);
    expect(selfReportFor('linux', null)!.kind, wire.DeviceKind.desktop);
    expect(selfReportFor('linux', null)!.client, isNull);
    expect(selfReportFor('ios', '1'), isNull);
  });

  group('over a session', () {
    late Directory dir;
    late List<HttpExchange> sent;
    setUp(() {
      dir = Directory.systemTemp.createTempSync('catenary-account-');
      sent = [];
    });
    tearDown(() => dir.deleteSync(recursive: true));

    Future<AppStore> started({DeviceSelfReport? selfReport, bool ready = true}) async {
      final credentials = openCredentialStore(dir.path);
      await enrollCredential(credentials, inProcessLock(), credential());
      credentials.close();
      writeAddress(dir.path, 'http://192.168.1.20:4012');
      final store = AppStore(SessionSeams(
        directory: dir.path,
        lifecycle: ManualLifecycle(),
        // The socket closes soon after it is made, which is a status change.
        connect: (url, protocols) {
          final socket = _DeadSocket();
          Timer(const Duration(milliseconds: 10), () => socket.onClose?.call(1006));
          return socket;
        },
        selfReport: selfReport,
        fetch: (x) async {
          sent.add(x);
          if (x.url.path == '/devices' && x.method == 'GET') {
            return HttpAnswer(200, jsonEncode(wire.DeviceListResponse(devices: threeDevices()).toJson()));
          }
          return x.method == 'GET' ? const HttpAnswer(503, '') : const HttpAnswer(204, '');
        },
        transportFactory: (cfg) => ready ? ReadyTransport(createTransport(cfg)) : createTransport(cfg),
      ));
      expect(await store.start(), isTrue);
      return store;
    }

    Iterable<HttpExchange> patches() => sent.where((x) => x.method == 'PATCH');

    test('the device reports itself once, on the first ready', () async {
      final store = await started(selfReport: selfReportFor('android', '0.33.0'));
      addTearDown(store.dispose);
      // A status change is what carries `ready` to the store.
      for (var i = 0; i < 200 && patches().isEmpty; i++) {
        await store.retryNow();
        await Future<void>.delayed(const Duration(milliseconds: 20));
      }
      await store.retryNow();
      await Future<void>.delayed(const Duration(milliseconds: 100));
      await store.retryNow();
      await Future<void>.delayed(const Duration(milliseconds: 100));
      expect(patches().single.url.path, '/devices/$thisId');
      expect(jsonDecode(patches().single.body!), {'kind': 'android', 'client': 'CATENARY 0.33.0'});
    });

    testWidgets('YOU opens the account, a long press the specimens, and signing out asks to re-enroll', (tester) async {
      tester.view.physicalSize = const Size(390, 844);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);
      final store = (await tester.runAsync(() => started(ready: false)))!;
      await tester.pumpWidget(CatenaryApp(store: store, initialMode: ThemeMode.dark, clock: () => now));
      // The banner pulses while it dials, so nothing here ever settles.
      Future<void> settle() async {
        for (var i = 0; i < 5; i++) {
          await tester.pump(const Duration(milliseconds: 400));
        }
      }

      await tester.longPress(find.text('YOU'));
      await settle();
      expect(find.byType(SpecimenScreen), findsOneWidget);
      tester.state<NavigatorState>(find.byType(Navigator)).pop();
      await settle();
      await tester.tap(find.text('YOU'));
      await settle();
      expect(row(thisId), findsOneWidget);
      await tester.tap(row(thisId));
      await settle();
      await tester.tap(find.text('SIGN OUT'));
      await settle();
      expect(find.byType(AccountScreen), findsNothing);
      expect(find.byType(EnrollScreen), findsOneWidget);
      await tester.pumpWidget(const SizedBox());
      await tester.runAsync(() async => store.dispose());
    });
  });
}

final class _DeadSocket implements WebSocketLike {
  @override
  void Function()? onOpen;
  @override
  void Function(Object? data)? onMessage;
  @override
  void Function(int? code)? onClose;

  @override
  void send(String data) => throw StateError('never open');

  @override
  void close([int? code, String? reason]) {}
}
