/// CANT-368 ruling 2: a changed pair ends the wait. `lib/src/pairchange.dart`
/// is the rule; each test is named after the web/src/transport/test/
/// pairchange.test.ts case it ports.
library;

import 'package:catenary_client/catenary_client.dart';
import 'package:catenary_wire/catenary_wire.dart';
import 'package:test/test.dart';

import 'credential_test.dart' show Context, FakeRefresh, accessTokenNo, firstRefresh, minute;
import 'harness.dart';

const hour = 60 * minute;

/// A transport over a refreshing credential, and every request it sent, by
/// path, with the time and the token.
final class PairRig {
  PairRig._(this.dir, this.r, this.ctx, this.refresh);

  final String dir;

  final Rig r;
  final Context ctx;
  final FakeRefresh refresh;
  final sent = <({String path, String token, int at})>[];

  /// The device's pair has [left] ms to run; the server accepts it when
  /// [accessLive], and every pair a refresh mints.
  static Future<PairRig> open({int left = 10000, bool accessLive = false}) async {
    final dir = tempDir();
    final clock = FakeClock();
    final refresh = FakeRefresh(clock);
    late final Context ctx;
    final r = Rig(clock: clock, seam: (r) => (ctx = Context(dir, refresh, clock, logger: r.logger)).layer);
    final x = PairRig._(dir, r, ctx, refresh);
    await enrollCredential(
      ctx.store,
      ctx.locks.call,
      StoredCredential(
        userId: me,
        deviceId: device,
        accessToken: token,
        accessExpiresAt: clock.now() + left,
        refreshToken: firstRefresh,
        refreshExpiresAt: clock.now() + 60 * 24 * hour,
      ),
    );
    return x;
  }

  List<({String path, String token, int at})> on(String path) => [for (final q in sent) if (q.path == path) q];

  /// The pair the server accepts now.
  String get live => refresh.rotations == 0 ? token : accessTokenNo(refresh.rotations);

  /// A pair with ten minutes left, so nothing is due until [rotate], over a
  /// server that accepts the live pair.
  static Future<PairRig> alive() async {
    final x = await PairRig.open(left: 10 * minute, accessLive: true);
    x.r.sync.answer = (req) {
      final bearer = req.authorization!.substring('Bearer '.length);
      x.sent.add((path: '/sync', token: bearer, at: x.r.clock.now()));
      return bearer == x.live ? bootstrapPage(req.after) : const HttpAnswer(401, '{"code":"unauthorized"}');
    };
    x.r.net.onDial = x.upgrade;
    return x;
  }

  /// Records an upgrade, and answers it as the server would.
  void upgrade(FakeSocket s) {
    final presented = record(s);
    if (presented != live) return s.fail();
    s.open();
    s.frame(ready());
  }

  String record(FakeSocket s) {
    final presented = s.protocols.last.substring('catenary.token.'.length);
    sent.add((path: '/ws', token: presented, at: r.clock.now()));
    return presented;
  }

  /// Makes the pair due and refreshes it, as any explicit caller would. `jump`
  /// runs no timer, so a wait that is waited out never ends.
  Future<void> rotate([Future<void> Function()? by]) async {
    r.clock.jump(9.5 * minute);
    await (by ?? r.t.refreshIfDue)();
    await flush();
  }

  List<String> get upgraded => [for (final q in on('/ws')) q.token];
  Stats get stats => r.t.status().stats;

  Map<String, int> counts(num until) => {
        '/ws': on('/ws').where((q) => q.at < until).length,
        '/sync': on('/sync').where((q) => q.at < until).length,
        '/refresh': on('/refresh').where((q) => q.at < until).length,
      };
}

void main() {
  // --- the scripts the rule must not move --------------------------------------

  test('TestARefusedHourSendsWhatItSentBefore', () async {
    final x = await PairRig.open();
    final until = x.r.clock.now() + hour;
    x.refresh.override = () {
      x.sent.add((path: '/refresh', token: '', at: x.r.clock.now()));
      throw const NetworkDown();
    };
    x.r.sync.answer = (req) {
      x.sent.add((path: '/sync', token: req.authorization!, at: x.r.clock.now()));
      return const HttpAnswer(401, '{"code":"unauthorized"}');
    };
    x.r.net.onDial = (s) {
      x.sent.add((path: '/ws', token: s.protocols.last, at: x.r.clock.now()));
      s.fail();
    };
    x.r.t.start();
    await x.r.clock.advance(hour);
    x.r.t.stop();
    expect(x.counts(until), {'/ws': 1, '/sync': 11, '/refresh': 11});
    expect(x.stats.dialsOnPairChange, 0, reason: 'no rotation, so the rule ends nothing');
  });

  test('TestEightHoursOfADeadNetworkSendsWhatItSentBefore', () async {
    final x = await PairRig.open();
    final until = x.r.clock.now() + 8 * hour;
    x.refresh.override = () {
      x.sent.add((path: '/refresh', token: '', at: x.r.clock.now()));
      throw const NetworkDown();
    };
    x.r.sync.answer = (req) {
      x.sent.add((path: '/sync', token: req.authorization!, at: x.r.clock.now()));
      return const NetworkDown();
    };
    x.r.net.onDial = (s) {
      x.sent.add((path: '/ws', token: s.protocols.last, at: x.r.clock.now()));
      s.fail();
    };
    x.r.t.start();
    await x.r.clock.advance(8 * hour);
    x.r.t.stop();
    expect(x.counts(until), {'/ws': 7204, '/sync': 7204, '/refresh': 1});
    expect(x.stats.dialsOnPairChange, 0);
    expect(x.stats.syncsWithheld, 0);
  }, timeout: const Timeout(Duration(minutes: 3)));

  // --- the rule ------------------------------------------------------------------

  /// What `minDraw` takes of a nominal wait.
  const draw = jitterFloor;

  test('TestASuccessfulRefreshSendsTheNextDialAtOnce', () async {
    final x = await PairRig.alive();
    x.r.net.onDial = (s) {
      x.r.net.onDial = x.upgrade;
      x.record(s);
      s.fail();
    };
    x.r.t.start();
    await flush();
    expect(x.stats.dials, 1);
    expect(x.r.t.status().nextDialAt, isNotNull, reason: 'a backoff is pending');
    await x.rotate();
    expect(x.upgraded, [token, accessTokenNo(1)]);
    expect(x.r.t.status().ready, isTrue);
    expect(x.stats.dialsOnPairChange, 1);
  });

  test('TestAnotherContextsRotationSendsTheNextDialOnceItIsFound', () async {
    final x = await PairRig.alive();
    x.r.net.onDial = (s) {
      x.r.net.onDial = x.upgrade;
      x.record(s);
      s.fail();
    };
    x.r.t.start();
    await flush();
    final other = Context(x.dir, x.refresh, x.r.clock);
    await x.rotate(() async => other.layer.attemptIfDue());
    expect(x.upgraded, [token], reason: 'nothing has told this context yet');
    x.r.t.catchUp();
    await flush();
    expect(x.upgraded, [token, accessTokenNo(1)]);
    expect(x.stats.dialsOnPairChange, 1);
  });

  test('TestASuccessfulRefreshEndsTheRefusedPollAtOnce', () async {
    final x = await PairRig.alive();
    x.refresh.override = () => throw const NetworkDown();
    x.r.sync.answer = (req) {
      final bearer = req.authorization!.substring('Bearer '.length);
      x.sent.add((path: '/sync', token: bearer, at: x.r.clock.now()));
      return bearer == token ? const HttpAnswer(401, '{"code":"unauthorized"}') : bootstrapPage(req.after);
    };
    x.r.net.onDial = (s) {
      if (s.protocols.last.endsWith(token)) {
        x.record(s);
        s.fail();
      } else {
        x.upgrade(s);
      }
    };
    x.r.t.start();
    for (var spent = 0; x.stats.dialsWithheld < 1 || x.stats.syncsWithheld < 1; spent += 100) {
      expect(spent, lessThan(minute), reason: 'both waits were never parked');
      await x.r.clock.advance(100);
    }
    x.refresh.override = null;
    final (dials, ended, pages) = (x.stats.dials, x.stats.dialsOnPairChange, x.on('/sync').length);
    await x.rotate();
    expect(x.r.t.status().ready, isTrue);
    expect(x.r.t.status().caughtUp, isTrue);
    expect(x.stats.dials, dials + 1);
    expect(x.upgraded.last, x.live);
    expect(x.on('/sync').length, greaterThan(pages), reason: 'the held /sync goes out too');
    expect(x.on('/sync').last.token, x.live);
    expect(x.stats.dialsOnPairChange, ended + 1, reason: 'the dial wait and not the /sync\'s');
  });

  test('TestARotationDuringTheDialLeavesNoWaitAfterIt', () async {
    final x = await PairRig.alive();
    FakeSocket? inFlight;
    x.r.net.onDial = (s) {
      x.record(s);
      inFlight = s;
      x.r.net.onDial = x.upgrade;
    };
    x.r.t.start();
    await flush();
    await x.rotate();
    x.r.t.catchUp();
    await flush();
    expect(x.on('/sync').last.token, accessTokenNo(1), reason: 'a /sync has gone out with the new token');
    expect(x.upgraded, [token]);
    inFlight!.fail();
    await flush();
    expect(x.upgraded, [token, accessTokenNo(1)]);
    expect(x.r.t.status().ready, isTrue);
    expect(x.stats.dialsOnPairChange, 1);
  });

  for (final (name, up, end, nominal) in <(String, void Function(FakeSocket), void Function(FakeSocket), num)>[
    ('after ready', (s) => s..open()..frame(ready()), (s) => s.serverClose(1006), backoffMinMs),
    ('without reaching ready', (s) => s.open(), (s) => s.serverClose(1006), backoffMinMs),
    (
      'with error{internal}',
      (s) => s.open(),
      (s) => s
        ..frame(const ServerError(code: ErrorCode.internal, message: 'x', retryable: true))
        ..serverClose(1008),
      backoffMaxMs,
    ),
  ]) {
    test('TestAnOpenedSessionKeepsItsBackoffAfterARotation: $name', () async {
      final x = await PairRig.alive();
      x.r.net.onDial = (s) => x.record(s);
      x.r.t.start();
      await flush();
      final s = x.r.net.last;
      up(s);
      await flush();
      await x.rotate();
      expect(x.upgraded, [token], reason: 'a rotation with the socket up dials nothing');
      end(s);
      await flush();
      expect(x.upgraded, [token], reason: 'the backoff is waited');
      expect(x.r.t.status().nextDialAt! - x.r.clock.now(), nominal * draw);
      expect(x.stats.dialsOnPairChange, 0);
    });
  }

  test('TestARefusedPollAfterARotatedSessionDoesNotSpin', () async {
    final x = await PairRig.alive();
    x.r.t.start();
    await flush();
    expect(x.r.t.status().ready, isTrue);
    await x.rotate();
    x.r.sync.answer = (_) => const HttpAnswer(401, '{"code":"unauthorized"}');
    x.refresh.override = () => throw const NetworkDown();
    x.r.t.catchUp();
    await flush();
    expect(x.r.t.status().tokenRefused, isTrue);
    expect(x.stats.chainLength, 1, reason: 'B refused and its refresh held');
    x.r.net.last.serverClose(1006);
    for (var spent = 0; x.stats.dialsWithheld < 1; spent += 100) {
      expect(spent, lessThan(minute), reason: 'the refused dial poll never started');
      await x.r.clock.advance(100);
    }
    final before = x.stats.dialsWithheld;
    await x.r.clock.advance(60 * backoffMaxMs);
    expect(x.stats.dialsWithheld - before, lessThanOrEqualTo(60));
    expect(x.upgraded, [token]);
    expect(x.stats.dialsOnPairChange, 0);
  });

  test('TestAChangedPairSendsNothingInATerminalState', () async {
    final x = await PairRig.alive();
    x.r.t.start();
    await flush();
    x.r.net.last.serverClose(4001);
    await flush();
    expect(x.r.t.status().terminal.kind, isNot(TerminalKind.none));
    final (dials, pages) = (x.on('/ws').length, x.on('/sync').length);
    await x.rotate(() async => x.ctx.layer.attemptIfDue());
    expect(x.ctx.layer.heldToken, accessTokenNo(1), reason: 'the pair did change');
    await x.r.clock.advance(hour);
    expect((x.on('/ws').length, x.on('/sync').length), (dials, pages));
    expect(x.stats.dialsOnPairChange, 0);
  });

  test('TestADialSentEarlyAdvancesTheRamp', () async {
    final x = await PairRig.alive();
    x.r.net.onDial = (s) {
      x.record(s);
      s.fail();
    };
    x.r.t.start();
    await flush();
    num nominal() => (x.r.t.status().nextDialAt! - x.r.clock.now()) / draw;
    expect(nominal(), backoffMinMs);
    await x.r.clock.advance(backoffMinMs * draw); // waited out; the second dial fails too
    expect(nominal(), 2 * backoffMinMs);
    await x.rotate(); // and the rule ends this one
    expect(x.upgraded, hasLength(3));
    expect(nominal(), 4 * backoffMinMs);
    expect(x.stats.dialsOnPairChange, 1);
  });
}
