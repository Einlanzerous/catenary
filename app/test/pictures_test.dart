// Fetched pictures (CANT-465): the disk cache's names and cap, no second
// request for a picture held, and everything the account takes with it: a
// re-enrollment, another account, a push wake that got to the journal first,
// and a download that outlives its session.
//
// Over real files in a temporary directory, a socket that never opens and a
// scripted media fetch, so nothing leaves the process.

import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:catenary/store/address.dart';
import 'package:catenary/store/app_store.dart';
import 'package:catenary/store/picture_cache.dart';
import 'package:catenary/store/pictures.dart';
import 'package:catenary/store/session.dart';
import 'package:catenary_client/catenary_client.dart';
import 'package:flutter_test/flutter_test.dart';

import 'app_store_test.dart' show credential, me, nadia, room;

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

const served = '/media/abc123?kid=1&sig=SIGNATURE';
final picture = Uint8List.fromList([0xff, 0xd8, 0xff, 1, 2, 3]);
final token43 = 'AbCdEfGhIjKlMnOpQrStUvWxYz0123456789_-AbCdE';

void main() {
  late Directory dir;
  late Directory cacheDir;
  late List<MediaExchange> requests;
  late ManualLifecycle lifecycle;
  late int forgotten;
  Completer<void>? gate;

  String pictures() => picturesDirectory(cacheDir.path);

  /// Every file under the cache directory, by name, but the owner's.
  List<String> files() => !Directory(pictures()).existsSync()
      ? []
      : ([
          for (final f in Directory(pictures()).listSync().whereType<File>())
            if (!f.path.endsWith('.owner')) f.uri.pathSegments.last,
        ]..sort());

  SessionSeams seams() => SessionSeams(
        directory: dir.path,
        cacheDirectory: cacheDir.path,
        lifecycle: lifecycle,
        connect: (url, protocols) => _DeadSocket(),
        fetch: (x) async => switch (x.url.path) {
          '/healthz' => const HttpAnswer(200, '{}'),
          '/enroll' => HttpAnswer(
              200,
              jsonEncode({
                'user_id': me,
                'device_id': '99999999-9999-4999-8999-999999999999',
                'access_token': 'a' * 43,
                'access_expires_at': '2100-01-01T00:00:00.000Z',
                'refresh_token': 'r' * 43,
                'refresh_expires_at': '2100-01-01T00:00:00.000Z',
              }),
            ),
          _ => const HttpAnswer(503, ''),
        },
        mediaFetch: (x) async {
          requests.add(x);
          await gate?.future;
          return MediaAnswer(200, picture, const {'content-type': 'image/jpeg'});
        },
        forgetDecoded: () => forgotten++,
      );

  Future<void> enrolled() async {
    final store = openCredentialStore(dir.path);
    await enrollCredential(store, inProcessLock(), credential());
    store.close();
    writeAddress(dir.path, 'https://chat.example.com');
  }

  Future<Session> start() async => ((await startSession(seams())) as SessionRunning).session;

  Future<Uint8List?> load(Session s, [String url = served]) async => switch (await s.pictures.load(url)) {
        PictureLoaded(:final bytes) => bytes,
        PictureNotLoaded() => null,
      };

  setUp(() {
    dir = Directory.systemTemp.createTempSync('catenary-pictures-');
    cacheDir = Directory.systemTemp.createTempSync('catenary-pictures-cache-');
    requests = [];
    lifecycle = ManualLifecycle();
    forgotten = 0;
    gate = null;
  });
  tearDown(() {
    dir.deleteSync(recursive: true);
    cacheDir.deleteSync(recursive: true);
  });

  group('Disk cache', () {
    test('a file is named by storage key and variant, and a picture held makes no request', () async {
      await enrolled();
      final s = await start();
      addTearDown(s.end);
      expect(await load(s), picture);
      expect(await s.pictures.load(served, thumb: true), isA<PictureLoaded>());
      expect(files(), ['abc123', 'abc123.thumb']);
      expect(files().join(), isNot(contains('SIGNATURE')));
      expect(requests.length, 2);
      expect(await load(s), picture);
      // Signed afresh, the same bytes.
      expect(await load(s, '/media/abc123?kid=2&sig=OTHER'), picture);
      expect(requests.length, 2);
    });

    test('a picture held is still held by the next session of the same enrollment', () async {
      await enrolled();
      final first = await start();
      await load(first);
      first.end();
      final second = await start();
      addTearDown(second.end);
      expect(await load(second), picture);
      expect(requests.length, 1);
    });

    test('no key names a directory, a temporary file or the owner\'s', () {
      expect(pictureFileName('a1b2', thumb: false), 'a1b2');
      for (final key in ['.owner', '..', '../x', 'a/b', 'x.tmp', 'x.thumb']) {
        final name = pictureFileName(key, thumb: false)!;
        expect(name, isNot(anyOf(contains('/'), contains('.'))), reason: key);
      }
      expect(pictureFileName('k' * 300, thumb: false), isNull);
    });

    test('the directory stays within the cap, the least recently used going first', () {
      expect(pictureCacheBytes, 200 * 1024 * 1024);
      final cache = PictureCache.open(pictures(), owner: 'o', maxBytes: 250)!;
      final hundred = Uint8List(100);
      cache.write('a', hundred);
      cache.write('b', hundred);
      cache.read('a');
      cache.write('c', hundred);
      expect(files(), ['a', 'c']);
      cache.write('huge', Uint8List(251));
      expect(files(), ['a', 'c'], reason: 'larger than the whole cache is not kept');
      // Over the cap on disk at open, as after a smaller cap or a kill.
      File('${pictures()}/d').writeAsBytesSync(Uint8List(100));
      File('${pictures()}/e.tmp').writeAsBytesSync(Uint8List(100));
      PictureCache.open(pictures(), owner: 'o', maxBytes: 250);
      expect(files().length, 2);
      expect(files(), isNot(contains('e.tmp')));
    });

    test('bytes that would not decode are dropped and not fetched again', () async {
      await enrolled();
      final s = await start();
      addTearDown(s.end);
      await load(s);
      s.pictures.forget(served);
      expect(files(), isEmpty);
      expect(await s.pictures.load(served), isA<PictureNotLoaded>().having((n) => n.permanent, 'permanent', isTrue));
      expect(requests.length, 1);
    });

    test('a cache directory the system cleared is made again', () async {
      await enrolled();
      final s = await start();
      addTearDown(s.end);
      await load(s);
      Directory(pictures()).deleteSync(recursive: true);
      expect(await load(s), picture);
      expect(requests.length, 2);
      expect(files(), ['abc123']);
      expect(File('${pictures()}/.owner').existsSync(), isTrue);
    });
  });

  group('Erased with the account', () {
    test('a re-enrollment of the SAME account leaves no picture on disk or decoded', () async {
      await enrolled();
      final store = AppStore(seams());
      addTearDown(store.dispose);
      await store.start();
      expect(await store.loadPicture(served), isA<PictureLoaded>());
      final scope = store.pictureScope;
      expect(files(), ['abc123']);

      await store.reenroll(token: token43, deviceName: 'Pixel', release: true);
      expect(files(), isEmpty);
      expect(forgotten, greaterThan(0));
      expect(store.pictureScope, isNot(same(scope)));
      expect(await store.loadPicture(served), isA<PictureLoaded>());
      expect(requests.length, 2, reason: 'fetched again');
    });

    for (final (who, userId) in [('another account', nadia), ('the same account on a new device', me)]) {
      test('opened for $who, a re-enrollment nothing erased for, it empties', () async {
        await enrolled();
        final first = await start();
        await load(first);
        first.end();
        final credentials = openCredentialStore(dir.path);
        await reenrollCredential(
          credentials,
          inProcessLock(),
          StoredCredential(
            userId: userId,
            deviceId: '99999999-9999-4999-8999-999999999999',
            accessToken: 'a' * 43,
            accessExpiresAt: 4102444800000,
            refreshToken: 'r' * 43,
            refreshExpiresAt: 4102444800000,
          ),
        );
        credentials.close();
        // A push wake claims the journal before the app is next opened.
        final journal = SqliteJournal.open('${dir.path}/$journalFileName');
        await journal.claim(userId);
        journal.close();

        final second = await start();
        addTearDown(second.end);
        expect(files(), isEmpty);
        expect(await load(second), picture);
        expect(requests.length, 2);
      });
    }

    test('a download that finishes after its session ended leaves nothing behind', () async {
      await enrolled();
      final s = await start();
      gate = Completer<void>();
      final loading = s.pictures.load(served);
      await pumpEventQueue();
      expect(requests.length, 1);
      s.end();
      gate!.complete();
      expect(await loading, isA<PictureNotLoaded>());
      await pumpEventQueue();
      expect(files(), isEmpty);
      expect(await s.pictures.load(served), isA<PictureNotLoaded>());
      expect(requests.length, 1);
    });

    test('a cache that cannot be opened is no cache, and pictures still load', () async {
      await enrolled();
      // A file where the directory would be.
      File(pictures()).writeAsStringSync('in the way');
      Directory(cacheDir.path).listSync();
      final s = await start();
      addTearDown(s.end);
      expect(await load(s), picture);
      expect(await load(s), picture);
      expect(requests.length, 2);
    });
  });

  test('the store says to ask again once the pair a picture was refused with is replaced', () async {
    final store = openCredentialStore(dir.path);
    final now = DateTime.now().millisecondsSinceEpoch;
    await enrollCredential(
      store,
      inProcessLock(),
      StoredCredential(
        userId: me,
        deviceId: '22222222-2222-4222-8222-222222222222',
        accessToken: 'o' * 43,
        accessIssuedAt: now - 15 * 60000,
        accessExpiresAt: now + 1000,
        refreshToken: 'r' * 43,
        refreshExpiresAt: now + 86400000,
      ),
    );
    store.close();
    writeAddress(dir.path, 'https://chat.example.com');

    var refreshAnswers = false;
    late Session session;
    final app = AppStore(SessionSeams(
      directory: dir.path,
      lifecycle: lifecycle,
      connect: (url, protocols) => _DeadSocket(),
      fetch: (x) async {
        if (x.url.path != '/refresh' || !refreshAnswers) return const HttpAnswer(503, '');
        final asked = jsonDecode(x.body!) as Map<String, dynamic>;
        return HttpAnswer(
          200,
          jsonEncode({
            'access_token': 'n' * 43,
            'access_expires_at': '2100-01-01T00:00:00.000Z',
            'refresh_token': asked['proposed_refresh_token'],
            'refresh_expires_at': '2100-01-01T00:00:00.000Z',
          }),
        );
      },
      mediaFetch: (x) async => x.headers['Authorization'] == 'Bearer ${'n' * 43}'
          ? MediaAnswer(200, picture)
          : MediaAnswer(401, Uint8List.fromList(utf8.encode('{"code":"unauthorized"}'))),
    ));
    addTearDown(app.dispose);
    app.onSession = (s, _) => session = s;
    var asks = 0;
    app.pictureRetry.addListener(() => asks++);
    await app.start();
    expect(await app.loadPicture(served), isA<PictureNotLoaded>().having((n) => n.permanent, 'permanent', isFalse));
    expect(asks, 0);

    refreshAnswers = true;
    await session.transport.refreshIfDue();
    await pumpEventQueue();
    expect(asks, 1);
    expect(await app.loadPicture(served), isA<PictureLoaded>());
  });

  test('the store says to ask again when connectivity returns or a conversation is reopened', () async {
    await enrolled();
    var asks = 0;
    final store = AppStore(seams());
    addTearDown(store.dispose);
    store.pictureRetry.addListener(() => asks++);
    expect(await store.loadPicture(served), isA<PictureNotLoaded>(), reason: 'no session yet');
    await store.start();
    await store.openThread(room);
    expect(asks, 1);
    lifecycle.emit(LifecycleEvent.offline);
    expect(asks, 1);
    lifecycle.emit(LifecycleEvent.online);
    expect(asks, 2);
  });
}
