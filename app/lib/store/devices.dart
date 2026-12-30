// The account's devices, as the account screen reads them (CANT-398): the
// Flutter twin of the sessions half of web/src/account.ts and of
// web/src/devices.ts. The calls and the held list are `catenary_client`'s
// `DevicesApi` and `DeviceBook` (CANT-397); this file is the vocabulary the
// widgets read, so that nothing outside lib/store/ imports that package.
//
// THE LIST IS ONLY EVER A RE-READ OF `GET /devices`. Nothing here edits a row
// from a 204 or from a revoke-others count.
//
// TWO WAYS TO FAIL, TWO SENTENCES (CANT-397's note on CANT-398). A refusal
// means the server answered and did not act, so only a refusal says "nothing
// was changed". No usable answer means the outcome is unknown, since the
// server may have committed: the list is read again and the sentence says what
// is not known.

import 'package:catenary_client/catenary_client.dart';
import 'package:catenary_wire/catenary_wire.dart' as wire;
import 'package:flutter/foundation.dart';

import 'when.dart';

/// What a row shows for a part of a self-report a device never sent.
const deviceDash = '—';

/// Days unseen at or beyond which a row is flagged `UNUSED 30+ DAYS`.
const unusedAfterDays = 30;

/// The longest device name the server takes, in bytes of UTF-8: the bound
/// enrollment has (`MaxDeviceNameBytes` in internal/store).
const maxDeviceNameBytes = 128;

/// What this install says of itself on launch (CANT-365 ruling 2). Display
/// only: nothing is authorized by it.
@immutable
class DeviceSelfReport {
  const DeviceSelfReport({required this.kind, this.client});

  final wire.DeviceKind kind;

  /// `CATENARY 0.33.0`, or null when the version could not be read.
  final String? client;
}

/// The report for [operatingSystem] (`Platform.operatingSystem`) at [version],
/// or null where this app has no kind to claim.
DeviceSelfReport? selfReportFor(String operatingSystem, String? version) {
  final kind = switch (operatingSystem) {
    'android' => wire.DeviceKind.android,
    'linux' => wire.DeviceKind.desktop,
    _ => null,
  };
  if (kind == null) return null;
  final v = version?.trim() ?? '';
  return DeviceSelfReport(kind: kind, client: v.isEmpty ? null : 'CATENARY $v');
}

/// One device as a row and its sheet show it. Everything a row says is derived
/// from these at render time; `UNUSED 30+ DAYS` is never stored.
@immutable
class DeviceView {
  const DeviceView({
    required this.id,
    required this.name,
    required this.isThis,
    this.kind,
    this.client,
    this.lastSeenAt,
    this.revokedAt,
  });

  final String id;
  final String name;

  /// The device this app is signed in as.
  final bool isThis;

  /// `WEB`, `ANDROID` or `DESKTOP`; null when the device never said, or said
  /// something this build does not know.
  final String? kind;
  final String? client;
  final DateTime? lastSeenAt;
  final DateTime? revokedAt;

  bool get revoked => revokedAt != null;

  /// Seen last at least [unusedAfterDays] ago. A device never seen is not
  /// flagged, and neither is this one or a revoked one.
  bool unused(DateTime now) {
    final seen = lastSeenAt;
    return !isThis && !revoked && seen != null && now.difference(seen) >= const Duration(days: unusedAfterDays);
  }

  /// `KIND · CLIENT · LAST SEEN …`, this device saying `ACTIVE NOW` because it
  /// is the one asking. An absent part is a dash.
  String metaLine(DateTime now) {
    final at = revokedAt;
    final seen = at != null
        ? 'REVOKED ${dayLabel(at)} · ${clockTime(at)}'
        : isThis
            ? 'ACTIVE NOW'
            : 'LAST SEEN ${_lastSeenWord(now)}';
    final c = client?.trim() ?? '';
    return [kind ?? deviceDash, c.isEmpty ? deviceDash : c, seen].join(' · ');
  }

  /// A clock today, a weekday within the week, then a count of days.
  String _lastSeenWord(DateTime now) {
    final seen = lastSeenAt;
    if (seen == null) return deviceDash;
    final days = now.difference(seen).inDays;
    return days < 7 ? railStamp(seen, now) : '$days DAYS';
  }
}

DeviceView _view(wire.Device d, String thisDeviceId) => DeviceView(
      id: d.id,
      name: d.name,
      isThis: d.id == thisDeviceId,
      kind: switch (d.kind) {
        wire.DeviceKind.web => 'WEB',
        wire.DeviceKind.android => 'ANDROID',
        wire.DeviceKind.desktop => 'DESKTOP',
        wire.DeviceKind.unknown || null => null,
      },
      client: d.client,
      lastSeenAt: d.lastSeenAt == null ? null : DateTime.parse(d.lastSeenAt!).toLocal(),
      revokedAt: d.revokedAt == null ? null : DateTime.parse(d.revokedAt!).toLocal(),
    );

/// Why the list could not be read at all.
@immutable
class DevicesLoadFailure {
  const DevicesLoadFailure(this.text, [this.code]);

  final String text;

  /// `ACCOUNT · 403`, when the server answered with a status.
  final String? code;
}

/// The account screen's state: one per visit.
final class AccountDevices extends ChangeNotifier {
  AccountDevices(this._api, this._thisDeviceId) : _book = DeviceBook(_api);

  final DevicesApi _api;
  final String _thisDeviceId;
  final DeviceBook _book;
  var _busy = false;
  var _disposed = false;
  DevicesLoadFailure? _loadFailure;
  String? _notice;

  /// False until a read has succeeded.
  bool get loaded => _book.loaded;

  /// A read or a change is in flight.
  bool get busy => _busy;

  /// Set when the list has never been read and the last try failed.
  DevicesLoadFailure? get loadFailure => _book.loaded ? null : _loadFailure;

  /// What the last change has to say when it did not simply work.
  String? get notice => _notice;

  List<DeviceView> get _all => [for (final d in _book.devices) _view(d, _thisDeviceId)];

  /// Oldest first, as the server lists them.
  List<DeviceView> get live => [for (final d in _all) if (!d.revoked) d];

  /// History, shown under the live rows.
  List<DeviceView> get revoked => [for (final d in _all) if (d.revoked) d];

  /// What "sign out everywhere else" would hit: derived, never stored.
  int get others => live.where((d) => !d.isThis).length;

  Future<void> load() => _run(() async {
        _loadFailure = null;
        _changed();
        final r = await _book.refresh();
        if (r is DeviceActionFailed) {
          _loadFailure = switch (r.cause) {
            DeviceRefused(:final status) => DevicesLoadFailure('The server answered with an error. Nothing was changed.', 'ACCOUNT · $status'),
            _ => const DevicesLoadFailure('The server did not answer. Nothing was changed.'),
          };
        }
      });

  Future<void> rename(String deviceId, String name) =>
      _change(() => _book.rename(deviceId, name), 'rename that device', 'that device was renamed');

  Future<void> revoke(String deviceId) => _change(() => _book.revoke(deviceId), 'revoke that device', 'that device was revoked');

  Future<void> revokeOthers() => _change(_book.revokeOthers, 'sign out the other devices', 'the other devices were signed out');

  /// Signs this device out, which is a revoke of itself with NO re-read: the
  /// credential that would make the read is the one just revoked. True when the
  /// server accepted it.
  Future<bool> signOut() async {
    var done = false;
    await _run(() async {
      final r = await _api.revoke(_thisDeviceId);
      switch (r) {
        case DeviceDone():
          done = true;
        case DeviceRefused():
          _notice = 'Could not sign this device out. Nothing was changed.';
        case DeviceUnreachable():
          await _unknown('this device was signed out');
      }
    });
    return done;
  }

  Future<void> _change(Future<DeviceAction> Function() call, String what, String whether) => _run(() async {
        switch (await call()) {
          case DeviceActionShown():
            break;
          case DeviceActionUnread():
            _notice = 'The server accepted that, but the list could not be read again. The list below may be out of date.';
          case DeviceActionFailed(cause: DeviceRefused()):
            _notice = 'Could not $what. Nothing was changed.';
          case DeviceActionFailed():
            await _unknown(whether);
        }
      });

  /// No usable answer: the server may have acted. Read the list again and say
  /// what is not known.
  Future<void> _unknown(String whether) async {
    final again = await _book.refresh();
    _notice = 'The server did not answer, so it is not known whether $whether. '
        '${again is DeviceActionShown ? 'The list below was read again just now.' : 'The list below may be out of date.'}';
  }

  /// One call at a time: a second while one is in flight does nothing.
  Future<void> _run(Future<void> Function() body) async {
    if (_busy) return;
    _busy = true;
    _notice = null;
    _changed();
    try {
      await body();
    } finally {
      _busy = false;
      _changed();
    }
  }

  void _changed() {
    if (!_disposed) notifyListeners();
  }

  @override
  void dispose() {
    _disposed = true;
    super.dispose();
  }
}
