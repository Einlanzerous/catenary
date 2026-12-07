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

HttpAnswer _list(List<Map<String, dynamic>> devices) => HttpAnswer(200, jsonEncode({'devices': devices}));

void main() {
  test('list is GET /devices with the bearer token; kind, client and last seen are optional', () async {
    final server = _Server((_, _) => _list([_device(_d1), _device(_d2, reported: true)]));
    final r = await server.api().list() as DeviceDone<List<Device>>;
    final x = server.requests.single;
    expect((x.method, x.url.toString(), x.headers['Authorization'], x.body), ('GET', 'https://catenary.test/devices', 'Bearer tok-1', null));
    expect(r.value[0].kind, isNull);
    expect(r.value[0].client, isNull);
    expect(r.value[0].lastSeenAt, isNull);
    expect(r.value[1].kind, DeviceKind.android);
    expect(r.value[1].client, 'CATENARY 0.9');
    expect(r.value[1].lastSeenAt, isNotNull);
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
    expect(await _Server((_, _) => throw Exception('no route')).api().list(), isA<DeviceUnreachable<List<Device>>>());
    expect(await _Server((_, _) => const HttpAnswer(502, '{"code":"x"}')).api().revoke(_d1), isA<DeviceUnreachable<void>>());
    expect(await _Server((_, _) => const HttpAnswer(200, '<html>portal</html>')).api().list(), isA<DeviceUnreachable<List<Device>>>());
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

  test('an unreachable answer is not a refusal: the outcome is unknown and the list is as it was', () async {
    final server = _Server((x, n) => n == 1 ? _list([_device(_d1), _device(_d2)]) : const HttpAnswer(502, 'bad gateway'));
    final book = DeviceBook(server.api());
    await book.refresh();
    final a = await book.revoke(_d2) as DeviceActionFailed;
    expect(a.cause, isA<DeviceUnreachable<Object?>>());
    expect(a.cause, isNot(isA<DeviceRefused<Object?>>()));
  });
}
