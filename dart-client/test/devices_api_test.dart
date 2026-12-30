/// `DevicesApi` and `DeviceBook` against a scripted `HttpFetch` (CANT-397): the
/// requests are the generated encoders', the answers the generated decoders',
/// and a mutation's result is a re-read. The same calls against a real server
/// are `TestTheDartDriverRunsTheDeviceCalls` in server/cmd/soakrig.
library;

import 'dart:async';
import 'dart:convert';

import 'package:catenary_client/catenary_client.dart';
import 'package:catenary_wire/catenary_wire.dart';
import 'package:test/test.dart';

const _cred = Credential(userId: '00000000-0000-4000-8000-000000000001', deviceId: '00000000-0000-4000-8000-0000000000d1', accessToken: 'tok-1');
const _d1 = '00000000-0000-4000-8000-0000000000d1';
const _d2 = '00000000-0000-4000-8000-0000000000d2';

Map<String, dynamic> _device(String id, {bool revoked = false, bool reported = false}) => {
      'id': id,
      'name': 'device $id',
      'created_at': '2026-12-01T10:00:00.000Z',
      if (revoked) 'revoked_at': '2026-12-02T10:00:00.000Z',
      if (reported) ...{'kind': 'android', 'client': 'CATENARY 0.9', 'last_seen_at': '2026-12-03T10:00:00.000Z'},
    };

final class _Server {
  _Server(this.answer);

  final HttpAnswer Function(HttpExchange x, int n) answer;
  final requests = <HttpExchange>[];

  Future<HttpAnswer> fetch(HttpExchange x) async {
    requests.add(x);
    return answer(x, requests.length);
  }

  DevicesApi api() => DevicesApi(baseUrl: 'https://catenary.test//', credential: HeldCredential(_cred), fetch: fetch);
}

HttpAnswer _list(List<Map<String, dynamic>> devices, {bool? canAdd}) =>
    HttpAnswer(200, jsonEncode({'devices': devices, 'can_add_device': ?canAdd}));

const _token = 'abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ';

const _minted = HttpAnswer(200, '{"enrollment_token":"$_token","enrollment_expires_at":"2026-12-29T12:10:00.000Z","link":"https://catenary.test/#enroll=$_token"}');

void main() {
  test('list is GET /devices with the bearer token; kind, client and last seen are optional', () async {
    final server = _Server((_, _) => _list([_device(_d1), _device(_d2, reported: true)]));
    final r = await server.api().list() as DeviceDone<DeviceListResponse>;
    final x = server.requests.single;
    expect((x.method, x.url.toString(), x.headers['Authorization'], x.body), ('GET', 'https://catenary.test/devices', 'Bearer tok-1', null));
    expect(r.value.devices[0].kind, isNull);
    expect(r.value.devices[0].client, isNull);
    expect(r.value.devices[0].lastSeenAt, isNull);
    expect(r.value.devices[1].kind, DeviceKind.android);
    expect(r.value.devices[1].client, 'CATENARY 0.9');
    expect(r.value.devices[1].lastSeenAt, isNotNull);
  });

  test('rename and report are PATCH /devices/{id} with only the fields given', () async {
    final server = _Server((_, _) => const HttpAnswer(204, ''));
    final api = server.api();
    expect(await api.rename(_d1, 'Pixel'), isA<DeviceDone<void>>());
    expect(await api.report(_d1, kind: DeviceKind.desktop, client: 'FIREFOX · LINUX'), isA<DeviceDone<void>>());
    expect(server.requests.map((x) => x.method), ['PATCH', 'PATCH']);
    expect(server.requests.map((x) => x.url.path), ['/devices/$_d1', '/devices/$_d1']);
    expect(jsonDecode(server.requests[0].body!), {'name': 'Pixel'});
    expect(jsonDecode(server.requests[1].body!), {'kind': 'desktop', 'client': 'FIREFOX · LINUX'});
    expect(server.requests[0].headers['Content-Type'], 'application/json');
  });

  test('an empty patch is a programming error and is not sent; unknown is never authored', () {
    final server = _Server((_, _) => const HttpAnswer(204, ''));
    expect(() => server.api().report(_d1), throwsArgumentError);
    expect(() => server.api().report(_d1, kind: DeviceKind.unknown), throwsArgumentError);
    expect(server.requests, isEmpty);
  });

  test('revoke is a bodiless POST /devices/{id}/revoke; revoke-others carries the server\'s count', () async {
    final server = _Server((x, _) => x.url.path.endsWith('/revoke-others') ? const HttpAnswer(200, '{"revoked":3}') : const HttpAnswer(204, ''));
    final api = server.api();
    expect(await api.revoke(_d2), isA<DeviceDone<void>>());
    final others = await api.revokeOthers() as DeviceDone<int>;
    expect(others.value, 3);
    expect(server.requests.map((x) => (x.method, x.url.path, x.body)), [('POST', '/devices/$_d2/revoke', null), ('POST', '/devices/revoke-others', null)]);
  });

  test('a refusal, a dead network, a 5xx and a page that is not Catenary are four different answers', () async {
    final refused = await _Server((_, _) => const HttpAnswer(400, '{"error":"x"}')).api().rename(_d1, '');
    expect((refused as DeviceRefused<void>).status, 400);
    final coded = await _Server((_, _) => const HttpAnswer(403, '{"code":"forbidden","error":"x"}')).api().revokeOthers();
    expect((coded as DeviceRefused<int>).code, 'forbidden');
    expect(await _Server((_, _) => throw Exception('no route')).api().list(), isA<DeviceUnreachable<DeviceListResponse>>());
    expect(await _Server((_, _) => const HttpAnswer(502, '{"code":"x"}')).api().revoke(_d1), isA<DeviceUnreachable<void>>());
    expect(await _Server((_, _) => const HttpAnswer(200, '<html>portal</html>')).api().list(), isA<DeviceUnreachable<DeviceListResponse>>());
    expect(await _Server((_, _) => const HttpAnswer(200, '{"devices":[]}')).api().revoke(_d1), isA<DeviceUnreachable<void>>(), reason: 'a revoke is answered 204');
  });

  test('a revoke shows its result from a re-read, not from the 204', () async {
    var revoked = false;
    final server = _Server((x, _) {
      if (x.method == 'POST') {
        revoked = true;
        return const HttpAnswer(204, '');
      }
      return _list([_device(_d1), _device(_d2, revoked: revoked)]);
    });
    final book = DeviceBook(server.api());
    expect(book.loaded, isFalse);
    await book.refresh();
    expect(book.devices.map((d) => d.revokedAt), [isNull, isNull]);
    final a = await book.revoke(_d2) as DeviceActionShown;
    expect(server.requests.map((x) => x.method), ['GET', 'POST', 'GET']);
    expect(a.devices.map((d) => d.revokedAt != null), [false, true]);
    expect(book.devices, a.devices);
  });

  test('revoke-others reports the count and holds the re-read', () async {
    var swept = false;
    final server = _Server((x, _) {
      if (x.method == 'POST') {
        swept = true;
        return const HttpAnswer(200, '{"revoked":1}');
      }
      return _list([_device(_d1), _device(_d2, revoked: swept)]);
    });
    final book = DeviceBook(server.api());
    await book.refresh();
    final a = await book.revokeOthers() as DeviceActionShown;
    expect(a.revoked, 1);
    expect(book.devices[1].revokedAt, isNotNull);
  });

  test('a failed call changes nothing in the held list', () async {
    // First answer lists; every later one refuses, errors or is not Catenary.
    var phase = 0;
    final server = _Server((x, _) {
      if (phase == 0) return _list([_device(_d1), _device(_d2)]);
      return switch (phase) {
        1 => const HttpAnswer(400, '{"error":"bad"}'),
        2 => throw Exception('network down'),
        _ => const HttpAnswer(503, 'busy'),
      };
    });
    final book = DeviceBook(server.api());
    await book.refresh();
    final held = book.devices;
    for (phase = 1; phase <= 3; phase++) {
      for (final a in [await book.revoke(_d2), await book.rename(_d2, 'x'), await book.revokeOthers(), await book.refresh()]) {
        expect(a, isA<DeviceActionFailed>(), reason: 'phase $phase');
      }
      expect(book.devices, same(held), reason: 'phase $phase');
    }
    // Only the first phase's failures are refusals.
    phase = 1;
    final refused = (await book.revoke(_d2) as DeviceActionFailed).cause;
    expect((refused as DeviceRefused).status, 400);
  });

  test('a mutation the server took whose re-read fails leaves the list as it was and says so', () async {
    final server = _Server((x, n) => x.method == 'GET' && n > 1 ? throw Exception('down') : (x.method == 'GET' ? _list([_device(_d1), _device(_d2)]) : const HttpAnswer(204, '')));
    final book = DeviceBook(server.api());
    await book.refresh();
    final held = book.devices;
    expect(await book.revoke(_d2), isA<DeviceActionUnread>());
    expect(book.devices, same(held));
  });

  test('overlapping reads: the one that started last is held, whichever finishes last', () async {
    final gates = <Completer<HttpAnswer>>[];
    final api = DevicesApi(baseUrl: 'https://catenary.test', credential: HeldCredential(_cred), fetch: (x) {
      final c = Completer<HttpAnswer>();
      gates.add(c);
      return c.future;
    });
    final book = DeviceBook(api);
    final older = book.refresh();
    final newer = book.refresh();
    await Future<void>.delayed(Duration.zero);
    expect(gates, hasLength(2));
    gates[1].complete(_list([_device(_d1), _device(_d2, revoked: true)]));
    await newer;
    gates[0].complete(_list([_device(_d1), _device(_d2)]));
    await older;
    expect(book.devices.map((d) => d.revokedAt != null), [false, true]);
  });

  test('added_by comes through the list, and is absent where the server omits it', () async {
    final server = _Server((_, _) => _list([_device(_d1), {..._device(_d2), 'added_by': _d1}]));
    final r = await server.api().list() as DeviceDone<DeviceListResponse>;
    expect(r.value.devices.map((d) => d.addedBy), [null, _d1]);
  });

  test('can_add_device is what the last read said; absent and false both mean no', () async {
    bool? say;
    var down = false;
    final server = _Server((_, _) => down ? throw Exception('down') : _list([_device(_d1)], canAdd: say));
    final book = DeviceBook(server.api());
    expect(book.canAddDevice, isFalse, reason: 'nothing read yet');
    say = true;
    await book.refresh();
    expect(book.canAddDevice, isTrue);
    down = true;
    await book.refresh();
    expect(book.canAddDevice, isTrue, reason: 'a failed read changes nothing');
    down = false;
    say = null;
    await book.refresh();
    expect(book.canAddDevice, isFalse, reason: 'a later list that omits it withdraws it');
    say = false;
    await book.refresh();
    expect(book.canAddDevice, isFalse);
  });

  test('reading the list never calls the mint route', () async {
    final server = _Server((_, _) => _list([_device(_d1)], canAdd: true));
    final book = DeviceBook(server.api());
    await book.refresh();
    await book.refresh();
    expect(server.requests.map((x) => (x.method, x.url.path)), [('GET', '/devices'), ('GET', '/devices')]);
  });

  test('addDevice is a bodiless POST /devices/enrollment and the 200 is the generated decoder\'s', () async {
    final server = _Server((_, _) => _minted);
    final r = await server.api().addDevice() as AddDeviceMinted;
    final x = server.requests.single;
    expect((x.method, x.url.toString(), x.body), ('POST', 'https://catenary.test/devices/enrollment', null));
    expect(x.headers, {'Authorization': 'Bearer tok-1'});
    expect(r.enrollment.enrollmentToken, _token);
    expect(r.enrollment.enrollmentExpiresAt, '2026-12-29T12:10:00.000Z');
    expect(r.enrollment.link, 'https://catenary.test/#enroll=$_token');
  });

  test('405 and 404 are not offered, whatever the body is', () async {
    for (final answer in const [
      HttpAnswer(405, 'Method Not Allowed\n'),
      HttpAnswer(404, '404 page not found\n'),
      HttpAnswer(404, '{"code":"not_found","error":"x"}'),
      HttpAnswer(405, ''),
    ]) {
      expect(await _Server((_, _) => answer).api().addDevice(), isA<AddDeviceNotOffered>(), reason: '${answer.status} ${answer.body}');
    }
  });

  test('429 carries the server\'s wait, and is still a rate limit without one', () async {
    final said = await _Server((_, _) => const HttpAnswer(429, '{"code":"rate_limited","retryable":true,"retry_after_sec":600,"message":"too many"}')).api().addDevice();
    expect((said as AddDeviceRateLimited).retryAfterSec, 600);
    final bare = await _Server((_, _) => const HttpAnswer(429, 'slow down')).api().addDevice();
    expect((bare as AddDeviceRateLimited).retryAfterSec, isNull);
  });

  test('a bot\'s 403 is a refusal; a 5xx, an odd 2xx, a portal page and a dead network are unreachable', () async {
    final bot = await _Server((_, _) => const HttpAnswer(403, '{"error":"a bot cannot add a device"}')).api().addDevice() as AddDeviceRefused;
    expect((bot.status, bot.code), (403, null));
    for (final answer in const [
      HttpAnswer(500, '{"code":"internal","retryable":true,"message":"enrollment mint failed"}'),
      HttpAnswer(502, 'bad gateway'),
      HttpAnswer(403, '<html>access denied</html>'),
      HttpAnswer(200, '<html>portal</html>'),
      HttpAnswer(200, '{}'),
      HttpAnswer(204, ''),
      HttpAnswer(302, '{}'),
    ]) {
      expect(await _Server((_, _) => answer).api().addDevice(), isA<AddDeviceUnreachable>(), reason: '${answer.status} ${answer.body}');
    }
    expect(await _Server((_, _) => throw Exception('no route')).api().addDevice(), isA<AddDeviceUnreachable>());
  });

  test('a 401 is refreshed and retried once, and never more', () async {
    final once = _Server((_, n) => n == 1 ? const HttpAnswer(401, '{"code":"unauthorized"}') : _minted);
    expect(await DevicesApi(baseUrl: 'https://catenary.test', credential: _Refreshes(), fetch: once.fetch).addDevice(), isA<AddDeviceMinted>());
    expect(once.requests.map((x) => x.headers['Authorization']), ['Bearer tok-1', 'Bearer tok-2']);

    final never = _Server((_, _) => const HttpAnswer(401, '{"code":"unauthorized"}'));
    expect(await DevicesApi(baseUrl: 'https://catenary.test', credential: _Refreshes(), fetch: never.fetch).addDevice(), isA<AddDeviceUnreachable>());
    expect(never.requests, hasLength(2));

    final held = _Server((_, _) => const HttpAnswer(401, '{"code":"unauthorized"}'));
    expect(await held.api().addDevice(), isA<AddDeviceUnreachable>(), reason: 'a credential that cannot refresh');
    expect(held.requests, hasLength(1));
  });

  test('the book hands a minted token back and reads nothing', () async {
    final server = _Server((x, _) => x.method == 'POST' ? _minted : _list([_device(_d1)], canAdd: true));
    final book = DeviceBook(server.api());
    await book.refresh();
    expect(await book.addDevice(), isA<AddDeviceMinted>());
    expect(server.requests.map((x) => x.method), ['GET', 'POST']);
    expect(book.canAddDevice, isTrue);
  });

  test('a stale tap answered 405 is not offered: the control is withdrawn and the list re-read', () async {
    var off = false;
    final server = _Server((x, _) => x.method == 'POST' ? const HttpAnswer(405, 'Method Not Allowed') : _list([_device(_d1), if (off) _device(_d2)], canAdd: off ? null : true));
    final book = DeviceBook(server.api());
    await book.refresh();
    off = true;
    expect(await book.addDevice(), isA<AddDeviceNotOffered>());
    expect(server.requests.map((x) => x.method), ['GET', 'POST', 'GET']);
    expect(book.canAddDevice, isFalse);
    expect(book.devices, hasLength(2), reason: 'the re-read is held');
  });

  test('not offered withdraws the control when the re-read fails, and an older read cannot restore it', () async {
    final old = Completer<HttpAnswer>();
    var gets = 0;
    final api = DevicesApi(baseUrl: 'https://catenary.test', credential: HeldCredential(_cred), fetch: (x) async {
      if (x.method == 'POST') return const HttpAnswer(404, 'no');
      return switch (++gets) {
        1 => _list([_device(_d1)], canAdd: true),
        2 => old.future,
        _ => throw Exception('down'),
      };
    });
    final book = DeviceBook(api);
    await book.refresh();
    final older = book.refresh();
    await Future<void>.delayed(Duration.zero);
    expect(await book.addDevice(), isA<AddDeviceNotOffered>());
    expect(book.canAddDevice, isFalse);
    old.complete(_list([_device(_d1)], canAdd: true));
    await older;
    expect(book.canAddDevice, isFalse);
  });

  test('an unreachable answer is not a refusal: the outcome is unknown and the list is as it was', () async {
    final server = _Server((x, n) => n == 1 ? _list([_device(_d1), _device(_d2)]) : const HttpAnswer(502, 'bad gateway'));
    final book = DeviceBook(server.api());
    await book.refresh();
    final a = await book.revoke(_d2) as DeviceActionFailed;
    expect(a.cause, isA<DeviceUnreachable<Object?>>());
    expect(a.cause, isNot(isA<DeviceRefused<Object?>>()));
  });
}

/// A credential whose refresh succeeds and hands out the next token.
final class _Refreshes implements CredentialSeam {
  var _token = 1;

  @override
  Future<Credential> current() async => Credential(userId: _cred.userId, deviceId: _cred.deviceId, accessToken: 'tok-$_token');
  @override
  Future<bool> onSyncUnauthorized(Credential presented) async {
    _token++;
    return true;
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => throw UnimplementedError('${invocation.memberName}');
}
