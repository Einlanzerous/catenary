/// NO LEAK, the Dart client's half (CANT-431, CANT-366): an add-device answer
/// is a token and a link that enroll as this person, and neither reaches a log
/// line, an error, a `toString`, the list a [DeviceBook] holds, a later request
/// or a file.
///
/// The call runs over the real `RefreshingCredential` and a real
/// `catenary.db`, with a refresh in the middle of it, so the one thing that
/// writes during a mint has written by the time the directory is read.
library;

import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:catenary_client/catenary_client.dart';
import 'package:test/test.dart';

import 'support.dart';

/// Shaped as a real token, and as nothing else in this test.
const _token = 'LEAKCANARYleakcanaryLEAKCANARYleakcanary_-X';

/// What any part of the token, whole or cut short, would still contain.
const _canary = 'LEAKCANARY';

const _expires = '2026-12-29T12:10:00.000Z';

/// The access token the refresh hands out, shaped as the wire requires.
final _access2 = 'a' * 43;

String _body({String token = _token, String expires = _expires}) =>
    jsonEncode({'enrollment_token': token, 'enrollment_expires_at': expires, 'link': 'https://catenary.test/#enroll=$token'});

/// Every answer that can carry the token, readable or not.
final _answers = <String, HttpAnswer>{
  'minted': HttpAnswer(200, _body()),
  // The generated decoder's error for this one quotes the value.
  'a token the decoder refuses': HttpAnswer(200, _body(token: '$_token!')),
  'a timestamp the decoder refuses, after the token': HttpAnswer(200, _body(expires: 'soon')),
  'not JSON': HttpAnswer(200, '${_body()}<'),
  'a 201': HttpAnswer(201, _body()),
  'a 500': HttpAnswer(500, _body()),
  'a 403': HttpAnswer(403, _body()),
  'a 405': HttpAnswer(405, _body()),
  'a 429': HttpAnswer(429, _body()),
};

/// Collects what is written to stdout or stderr.
final class _Sink implements Stdout {
  _Sink(this.into);

  final StringBuffer into;

  @override
  void write(Object? object) => into.write(object);
  @override
  void writeln([Object? object = '']) => into.writeln(object);
  @override
  void writeAll(Iterable<Object?> objects, [String sep = '']) => into.writeAll(objects, sep);
  @override
  void writeCharCode(int charCode) => into.writeCharCode(charCode);
  @override
  void add(List<int> data) => into.write(utf8.decode(data, allowMalformed: true));
  @override
  dynamic noSuchMethod(Invocation invocation) => throw UnimplementedError('${invocation.memberName}');
}

void main() {
  for (final MapEntry(key: name, value: answer) in _answers.entries) {
    test('nothing keeps the token or the link: $name', () async {
      final dir = tempDir();
      final store = SqliteCredentialStore.open('$dir/catenary.db');
      addTearDown(store.close);
      final now = DateTime.utc(2026, 12, 29, 12).millisecondsSinceEpoch;
      String at(int ms) => DateTime.fromMillisecondsSinceEpoch(now + ms, isUtc: true).toIso8601String();
      final lock = inProcessLock();
      await enrollCredential(
        store,
        lock,
        StoredCredential(
          userId: me,
          deviceId: uuid(3),
          accessToken: 'access-1',
          accessExpiresAt: now + 900000,
          refreshToken: 'refresh-1',
          refreshExpiresAt: now + 86400000,
          accessIssuedAt: now,
          clockOffsetMs: 0,
          chain: const [],
          lastSentAt: null,
        ),
      );

      final requests = <HttpExchange>[];
      var mints = 0;
      Future<HttpAnswer> fetch(HttpExchange x) async {
        requests.add(x);
        if (x.url.path == '/refresh') {
          final proposal = (jsonDecode(x.body!) as Map<String, dynamic>)['proposed_refresh_token'];
          return HttpAnswer(200, jsonEncode({'access_token': _access2, 'access_expires_at': at(900000), 'refresh_token': proposal, 'refresh_expires_at': at(86400000)}));
        }
        if (x.url.path == '/devices') return const HttpAnswer(200, '{"devices":[],"can_add_device":true}');
        return ++mints == 1 ? const HttpAnswer(401, '{"code":"unauthorized"}') : answer;
      }

      final logged = StringBuffer();
      final opened = <String>[];
      late final AddDeviceResult result;
      late final DeviceBook book;
      await IOOverrides.runZoned(
        () => runZoned(
          () async {
            final credential = RefreshingCredential(baseUrl: 'https://catenary.test', store: store, lock: lock, fetch: fetch, now: () => now);
            book = DeviceBook(DevicesApi(baseUrl: 'https://catenary.test', credential: credential, fetch: fetch));
            await book.refresh();
            result = await book.addDevice();
            await book.refresh();
          },
          zoneSpecification: ZoneSpecification(print: (_, _, _, line) => logged.writeln(line)),
        ),
        stdout: () => _Sink(logged),
        stderr: () => _Sink(logged),
        createFile: (path) {
          opened.add(path);
          return Zone.root.run(() => File(path));
        },
      );

      // The run did what the name says: the refresh happened and both mints
      // were sent.
      expect(mints, 2);
      expect((await store.read())!.accessToken, _access2);
      expect(result, name == 'minted' ? isA<AddDeviceMinted>() : isNot(isA<AddDeviceMinted>()));

      expect(logged.toString(), isNot(contains(_canary)), reason: 'a log line');
      expect('$result', isNot(contains(_canary)), reason: 'toString of the result');
      if (result case AddDeviceMinted(:final enrollment)) expect('$enrollment', isNot(contains(_canary)), reason: 'toString of the wire type');
      expect('$book ${book.devices} ${book.canAddDevice}', isNot(contains(_canary)), reason: 'the book');
      for (final x in requests) {
        expect('${x.url} ${x.headers} ${x.body}', isNot(contains(_canary)), reason: 'a ${x.method} ${x.url.path} request');
      }
      expect(opened, isEmpty, reason: 'the call opened a file of its own');
      final files = Directory(dir).listSync(recursive: true).whereType<File>().toList();
      expect(files, isNotEmpty);
      for (final f in files) {
        expect(latin1.decode(f.readAsBytesSync()), isNot(contains(_canary)), reason: f.path);
      }
    });
  }

  test('a fetch that fails quoting the answer is not passed on', () async {
    final r = await DevicesApi(
      baseUrl: 'https://catenary.test',
      credential: HeldCredential(Credential(userId: me, deviceId: uuid(3), accessToken: 'access-1')),
      fetch: (_) async => throw HttpException('bad response ${_body()}'),
    ).addDevice();
    expect(r, isA<AddDeviceUnreachable>());
    expect('$r', isNot(contains(_canary)));
  });

  // The structural half: the file that holds the token for the length of one
  // call has no way to keep it. Proved against a planted line every run.
  test('devices_api.dart reaches no store, journal, outbox, file or log', () {
    const allowed = {'dart:async', 'dart:convert', 'package:catenary_wire/catenary_wire.dart', 'credential.dart', 'io_seams.dart', 'seams.dart'};
    List<String> breaks(String source) => [
          for (final m in RegExp(r'''^\s*(?:import|export)\s+['"]([^'"]+)['"]''', multiLine: true).allMatches(source))
            if (!allowed.contains(m.group(1))) 'imports ${m.group(1)}',
          for (final m in RegExp(r'\b(print|Logger|StderrLogger|stderr|stdout|File|log)\b\s*[(.]').allMatches(source)) 'uses ${m.group(1)}',
        ];
    final source = File('lib/src/devices_api.dart').readAsStringSync();
    expect(breaks(source), isEmpty);
    expect(breaks("$source\nimport 'sqlite_journal.dart';\n"), ['imports sqlite_journal.dart']);
    expect(breaks('$source\nvoid f(String t) => print(t);\n'), ['uses print']);
    expect(breaks('$source\nvoid f() => const StderrLogger().info("x");\n'), isNotEmpty);
  });
}
