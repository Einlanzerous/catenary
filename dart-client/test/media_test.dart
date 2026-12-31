/// The media fetcher (CANT-465), over the real refreshing credential: where the
/// token goes, one refresh for many pictures, the bound on the chain, and what
/// each refusal stops.
library;

import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:catenary_client/catenary_client.dart';
import 'package:catenary_wire/catenary_wire.dart';
import 'package:test/test.dart';

import 'harness.dart';

const base = 'https://chat.example.com';
const minute = 60000;
const key = 'a1b2c3';

String served([String k = key]) => '/media/$k?kid=1&sig=SIGNATURE';
/// A minted token in the wire's 43-character shape.
String accessToken(int n) => 'access-$n'.padRight(43, 'x');
final picture = Uint8List.fromList([0xff, 0xd8, 0xff, 1, 2, 3]);

MediaAnswer ok() => MediaAnswer(200, picture, const {'content-type': 'image/jpeg'});
MediaAnswer unauthorized() => MediaAnswer(401, Uint8List.fromList(utf8.encode('{"code":"unauthorized"}')));
MediaAnswer status(int code, [String body = '']) => MediaAnswer(code, Uint8List.fromList(utf8.encode(body)));

/// The server and `/refresh` together: a picture is served to a token in
/// [valid], and a refresh mints one.
final class Rig {
  final clock = FakeClock();
  final store = MemoryCredentialStore();
  late final RefreshingCredential cred;
  late final MediaFetcher fetcher;

  final pictures = <MediaExchange>[];
  var posts = 0;
  var rotations = 0;
  final valid = {'access-0'};

  /// Replaces the default answer to a picture, or to `/refresh`.
  FutureOr<MediaAnswer> Function(MediaExchange x)? media;
  FutureOr<HttpAnswer> Function()? refresh;

  String bearer(MediaExchange x) => x.headers['Authorization']!.substring('Bearer '.length);
  int get links => cred.status().chainLength;

  static Future<Rig> make() async {
    final r = Rig();
    final now = r.clock.now();
    await enrollCredential(
      r.store,
      inProcessLock(),
      StoredCredential(
        userId: me,
        deviceId: uuid(3),
        accessToken: 'access-0',
        accessIssuedAt: now,
        accessExpiresAt: now + 15 * minute,
        refreshToken: 'refresh-0'.padRight(43, 'x'),
        refreshExpiresAt: now + 30 * 24 * 60 * minute,
      ),
    );
    r.cred = RefreshingCredential(
      baseUrl: base,
      store: r.store,
      lock: inProcessLock(),
      now: r.clock.now,
      timers: r.clock,
      logger: ListLogger(),
      fetch: r._post,
    );
    r.fetcher = MediaFetcher(
      baseUrl: base,
      credential: r.cred,
      timers: r.clock,
      fetch: (x) async {
        r.pictures.add(x);
        final o = r.media;
        if (o != null) return o(x);
        return r.valid.contains(r.bearer(x)) ? ok() : unauthorized();
      },
    );
    return r;
  }

  Future<HttpAnswer> _post(HttpExchange x) async {
    expect('${x.url}', '$base/refresh');
    posts++;
    final o = refresh;
    if (o != null) return o();
    final req = RefreshRequest.fromJson(jsonDecode(x.body!) as Map<String, dynamic>);
    final token = accessToken(++rotations);
    valid
      ..clear()
      ..add(token);
    final now = clock.now();
    String time(num ms) => DateTime.fromMillisecondsSinceEpoch(ms.toInt(), isUtc: true).toIso8601String();
    return HttpAnswer(
      200,
      jsonEncode(RefreshResponse(
        accessToken: token,
        accessExpiresAt: time(now + 15 * minute),
        refreshToken: req.proposedRefreshToken!,
        refreshExpiresAt: time(now + 30 * 24 * 60 * minute),
      ).toJson()),
      {'date': HttpDate.format(DateTime.fromMillisecondsSinceEpoch(now.toInt(), isUtc: true))},
    );
  }

  Future<MediaResult> get([String k = key]) => fetcher.fetch(fetcher.ref(served(k))!);

  Future<List<MediaResult>> ten([String prefix = 'p']) => Future.wait([for (var i = 0; i < 10; i++) get('$prefix$i')]);
}

Matcher failed(MediaFailure why) => isA<MediaFailed>().having((f) => f.why, 'why', why);
final fetched = isA<MediaFetched>();

Never unreachable() => throw const SocketException('unreachable');

void main() {
  group('Bearer confinement', () {
    test('a served /media/ URL is asked for at the enrolled origin under /device-media/', () async {
      final r = await Rig.make();
      expect(await r.get(), fetched);
      expect('${r.pictures.single.url}', '$base/device-media/$key?kid=1&sig=SIGNATURE');
      expect(r.pictures.single.headers, {'Authorization': 'Bearer access-0'});
      expect(await r.fetcher.fetch(r.fetcher.ref(served(), thumb: true)!), fetched);
      expect('${r.pictures.last.url}', '$base/device-media/$key?kid=1&sig=SIGNATURE&v=thumb');
    });

    test('an absolute URL, another path or a walk out of the route is no reference, so no request', () async {
      final r = await Rig.make();
      for (final bad in [
        'https://evil.example/media/$key?kid=1&sig=s',
        'http://chat.example.com/media/$key?kid=1&sig=s',
        '//evil.example/media/$key',
        '/refresh',
        '/devices/x',
        '/media',
        '/media/',
        '/media/../refresh',
        '/media/%2e%2e/refresh',
        '/media/.%2E/%2E./sync',
        'media/$key',
        '/media/$key#x',
        '',
      ]) {
        expect(r.fetcher.ref(bad), isNull, reason: bad);
      }
      // What looks like a host after the prefix is a path.
      expect(r.fetcher.ref('/media//evil.example/x?kid=1')?.key, '/evil.example/x');
      expect(r.pictures, isEmpty);
    });

    test('over dart:io a redirect is not followed, so the other host is never asked', () async {
      final elsewhere = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      addTearDown(() => elsewhere.close(force: true));
      addTearDown(() => server.close(force: true));
      var stolen = 0;
      elsewhere.listen((q) {
        stolen++;
        q.response.close();
      });
      final seen = <String?>[];
      var code = 302;
      server.listen((q) {
        seen.add(q.headers.value('authorization'));
        q.response
          ..statusCode = code
          ..headers.set('location', 'http://127.0.0.1:${elsewhere.port}/device-media/$key')
          ..close();
      });
      final fetcher = MediaFetcher(
        baseUrl: 'http://127.0.0.1:${server.port}',
        credential: HeldCredential(Credential(userId: me, deviceId: uuid(3), accessToken: 'tok')),
      );
      for (code in [301, 302, 303, 307, 308]) {
        fetcher.retryFailed();
        expect(await fetcher.fetch(fetcher.ref(served())!), failed(MediaFailure.unavailable), reason: '$code');
      }
      expect(seen, List.filled(5, 'Bearer tok'));
      expect(stolen, 0);
    });
  });

  group('over dart:io', () {
    Future<(HttpServer, Uri)> serve(void Function(HttpRequest q) on) async {
      final s = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
      addTearDown(() => s.close(force: true));
      s.listen(on);
      return (s, Uri.parse('http://127.0.0.1:${s.port}/device-media/$key'));
    }

    test('the bytes arrive whole, with progress against the declared length', () async {
      final body = Uint8List.fromList(List.generate(300000, (i) => i & 0xff));
      final (_, url) = await serve((q) {
        q.response
          ..headers.contentType = ContentType('image', 'jpeg')
          ..contentLength = body.length
          ..add(body)
          ..close();
      });
      final heard = <(int, int?)>[];
      final res = await ioMediaFetch(MediaExchange(url: url, headers: const {}, abort: Completer<void>().future, maxBytes: 1 << 20, onProgress: (a, b) => heard.add((a, b))));
      expect(res.status, 200);
      expect(res.bytes, body);
      expect(res.headers['content-type'], 'image/jpeg');
      expect(heard.last, (body.length, body.length));
    });

    test('a body over the cap is abandoned', () async {
      final (_, url) = await serve((q) => q.response
        ..add(Uint8List(4096))
        ..close());
      expect(
        ioMediaFetch(MediaExchange(url: url, headers: const {}, abort: Completer<void>().future, maxBytes: 1024)),
        throwsA(isA<MediaTooLarge>()),
      );
    });

    test('abort ends a response that has stalled', () async {
      final (_, url) = await serve((q) {
        q.response
          ..bufferOutput = false
          ..contentLength = 100
          ..add(Uint8List(10));
      });
      final abort = Completer<void>();
      final res = ioMediaFetch(MediaExchange(url: url, headers: const {}, abort: abort.future, maxBytes: 1024, onProgress: (_, _) => abort.complete()));
      await expectLater(res, throwsA(isA<HttpException>()));
    });
  });

  group('One refresh', () {
    test('ten pictures with a token the clock shows expired make one POST /refresh and ten fetches', () async {
      final r = await Rig.make();
      r.clock.jump(20 * minute);
      r.valid.clear();
      expect(await r.ten(), everyElement(fetched));
      expect(r.posts, 1);
      expect(r.pictures.map(r.bearer), List.filled(10, accessToken(1)));
    });

    test('ten pictures the server refuses while the clock shows the token live make one POST /refresh and ten fetches', () async {
      final r = await Rig.make();
      r.valid.clear();
      expect(await r.ten(), everyElement(fetched));
      expect(r.posts, 1);
      expect(r.pictures.length, 20);
    });

    test('a 401 that lands after the repair is done retries with the new pair and refreshes nothing', () async {
      final r = await Rig.make();
      final late_ = Completer<void>();
      r.valid.clear();
      r.media = (x) async {
        if ('${x.url}'.contains('/slow?') && r.bearer(x) == 'access-0') await late_.future;
        return r.valid.contains(r.bearer(x)) ? ok() : unauthorized();
      };
      final slow = r.get('slow');
      expect(await r.get('fast'), fetched);
      late_.complete();
      expect(await slow, fetched);
      expect(r.posts, 1);
    });
  });

  group('Refresh bound', () {
    test('a due token and an unreachable /refresh: ten pictures and a reopen add one link', () async {
      final r = await Rig.make();
      r.clock.jump(11 * minute);
      r.refresh = unreachable;
      expect(await r.ten(), everyElement(fetched), reason: 'the held pair is still good');
      expect(r.links, 1);
      r.clock.jump(10 * minute);
      r.fetcher.retryFailed();
      // A 200 is not Catenary answering the refresh chain's question.
      expect(await r.ten('again'), everyElement(fetched));
      expect(r.posts, 1);
      expect(r.links, 1);
    });

    test('with the media unreachable too, the same: one link', () async {
      final r = await Rig.make();
      r.clock.jump(20 * minute);
      r.refresh = unreachable;
      r.media = (_) => unreachable();
      expect(await r.ten(), everyElement(failed(MediaFailure.unavailable)));
      r.fetcher.retryFailed();
      expect(await r.ten(), everyElement(failed(MediaFailure.unavailable)));
      expect(r.posts, 1);
      expect(r.links, 1);
    });

    test('a picture\'s 401 is Catenary answering: it reopens refreshing once the backoff has passed', () async {
      final r = await Rig.make();
      r.clock.jump(11 * minute);
      r.refresh = unreachable;
      expect(await r.get('one'), fetched);
      expect(r.posts, 1);
      r.clock.jump(minute);
      r.valid.clear();
      expect(await r.get('two'), failed(MediaFailure.unauthorized));
      expect(r.posts, 2);
      expect(r.links, 2);
    });
  });

  group('No retry loop', () {
    test('after a 403 or a 404 that picture is never asked for again', () async {
      final r = await Rig.make();
      for (final code in [403, 404]) {
        r.media = (_) => status(code);
        expect(await r.get('k$code'), failed(MediaFailure.gone));
        r.media = null;
        r.fetcher.retryFailed();
        expect(await r.get('k$code'), failed(MediaFailure.gone));
      }
      expect(r.pictures.length, 2);
      expect(await r.get('other'), fetched);
    });

    test('only a person\'s retry asks again for a 403, and only for that picture', () async {
      final r = await Rig.make();
      r.media = (_) => status(403);
      expect(await r.get('a'), failed(MediaFailure.gone));
      expect(await r.get('b'), failed(MediaFailure.gone));
      r.media = null;
      r.fetcher.retryFailed();
      expect(await r.get('a'), failed(MediaFailure.gone));
      r.fetcher.retry(r.fetcher.ref(served('a'))!);
      expect(await r.get('a'), fetched);
      expect(await r.get('b'), failed(MediaFailure.gone));
      expect(r.pictures.length, 3);
    });

    test('after a 5xx, a hop\'s 401, a page or a network failure it is asked again only after retryFailed', () async {
      final r = await Rig.make();
      final answers = <FutureOr<MediaAnswer> Function(MediaExchange)>[
        (_) => status(500),
        (_) => status(429),
        (_) => status(401, '<html>sign in</html>'),
        (_) => MediaAnswer(200, picture, const {'content-type': 'text/html'}),
        (_) => status(200),
        (_) => unreachable(),
      ];
      for (var i = 0; i < answers.length; i++) {
        r.media = answers[i];
        final before = r.pictures.length;
        expect(await r.get('n$i'), failed(MediaFailure.unavailable), reason: '$i');
        r.media = null;
        expect(await r.get('n$i'), failed(MediaFailure.unavailable), reason: '$i');
        expect(r.pictures.length, before + 1, reason: '$i');
        r.fetcher.retryFailed();
        expect(await r.get('n$i'), fetched, reason: '$i');
      }
      expect(r.posts, 0, reason: 'a hop\'s 401 refreshes nothing');
    });

    test('after an unrepaired 401 no picture is asked for with that token, and they are once it changes', () async {
      final r = await Rig.make();
      r.valid.clear();
      r.refresh = unreachable;
      expect(await r.ten(), everyElement(failed(MediaFailure.unauthorized)));
      expect(r.posts, 1);
      expect(r.pictures.length, 10);
      r.fetcher.retryFailed();
      expect(await r.get('other'), failed(MediaFailure.unauthorized));
      expect(r.pictures.length, 10);
      expect(r.fetcher.pairMoved(), isFalse);

      // Somebody else's refresh, once /refresh answers again.
      r.refresh = null;
      expect(await r.cred.refreshAfter401('access-0'), RefreshOutcome.held);
      r.clock.jump(minute);
      r.cred.answered();
      expect(await r.cred.refreshAfter401('access-0'), RefreshOutcome.refreshed);
      expect(r.fetcher.pairMoved(), isTrue);
      expect(r.fetcher.pairMoved(), isFalse, reason: 'once');
      expect(await r.get('other'), fetched);
    });

    test('a person\'s retry sends one request past a refused token and leaves the refusal for pairMoved', () async {
      final r = await Rig.make();
      r.valid.clear();
      r.refresh = unreachable;
      expect(await r.get('a'), failed(MediaFailure.unauthorized));
      final sent = r.pictures.length;
      expect(await r.get('b'), failed(MediaFailure.unauthorized));
      expect(r.pictures.length, sent, reason: 'nobody asks again by itself');
      r.fetcher.retry(r.fetcher.ref(served('b'))!);
      expect(await r.get('b'), failed(MediaFailure.unauthorized));
      expect(r.pictures.length, sent + 1, reason: 'one press, one request');
      expect(await r.get('b'), failed(MediaFailure.unauthorized));
      expect(r.pictures.length, sent + 1);

      r.refresh = null;
      expect(await r.cred.refreshAfter401('access-0'), RefreshOutcome.held);
      r.clock.jump(minute);
      r.cred.answered();
      expect(await r.cred.refreshAfter401('access-0'), RefreshOutcome.refreshed);
      expect(r.fetcher.pairMoved(), isTrue, reason: 'the retry did not spend the others\' refusal');
    });

    test('a database error answers 401 to a good token: asking resumes after a successful refresh', () async {
      final r = await Rig.make();
      r.media = (_) => unauthorized();
      expect(await r.get('one'), failed(MediaFailure.unauthorized), reason: 'a second 401, after the repair');
      expect(r.posts, 1);
      expect(r.pictures.length, 2);
      expect(await r.get('two'), failed(MediaFailure.unauthorized));
      expect(await r.get('one'), failed(MediaFailure.unauthorized));
      expect(r.pictures.length, 2, reason: 'nothing more is sent with a refused token');

      r.media = null;
      r.clock.jump(11 * minute); // the pair falls due, and a picture refreshes it
      expect(await r.get('one'), fetched);
      expect(await r.get('two'), fetched);
      expect(r.posts, 2);
    });
  });

  test('calls for one picture share a request, and each hears its progress', () async {
    final r = await Rig.make();
    final open = Completer<void>();
    r.media = (x) async {
      await open.future;
      x.onProgress!(3, 6);
      return ok();
    };
    final heard = <int>[];
    final ref = r.fetcher.ref(served())!;
    final a = r.fetcher.fetch(ref, onProgress: (n, _) => heard.add(n));
    final b = r.fetcher.fetch(ref, onProgress: (n, _) => heard.add(n));
    open.complete();
    expect(await a, fetched);
    expect(await b, fetched);
    expect(r.pictures.length, 1);
    expect(heard, [3, 3]);
  });

  test('a request with no byte for the stall time is aborted', () async {
    final r = await Rig.make();
    var aborted = false;
    r.media = (x) {
      x.abort.then((_) => aborted = true);
      return Completer<MediaAnswer>().future;
    };
    final got = r.get();
    await r.clock.advance(mediaStallMs + 1);
    expect(await got, failed(MediaFailure.unavailable));
    expect(aborted, isTrue);
  });

  test('a closed fetcher aborts what is in flight and sends nothing', () async {
    final r = await Rig.make();
    var aborted = false;
    r.media = (x) {
      x.abort.then((_) => aborted = true);
      return Completer<MediaAnswer>().future;
    };
    final got = r.get();
    await flush();
    r.fetcher.close();
    expect(await got, failed(MediaFailure.closed));
    expect(aborted, isTrue);
    expect(await r.get('next'), failed(MediaFailure.closed));
    expect(r.pictures.length, 1);
  });
}
