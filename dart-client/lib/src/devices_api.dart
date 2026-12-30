/// The account's device calls (CANT-397, the Dart half of CANT-365): the list,
/// the own-device PATCH (rename and self-report), revoke one, sign out
/// everywhere else, add a device (CANT-431, the Dart half of CANT-366), and
/// [DeviceBook], the list a screen holds.
///
/// THE BODIES ARE THE GENERATED ENCODERS' AND THE ANSWERS THE GENERATED
/// DECODERS' (`DevicePatchRequest`, `DeviceListResponse`,
/// `DeviceRevokeOthersResponse`, `DeviceEnrollmentResponse`); nothing here is
/// a second definition of a wire type. A 2xx whose body does not decode is not an answer from Catenary
/// (a captive portal's page is a 200) and is [DeviceUnreachable].
///
/// A MUTATION'S RESULT IS A RE-READ (CANT-365's criterion: "a revoke or
/// revoke-all shows its result from a re-read of GET /devices, never from the
/// mutation response alone"). [DeviceBook] never edits its held list from a
/// 204 or from `revoked: 3`: after a mutation the server accepted it reads
/// `GET /devices` again and holds THAT. A call that was refused or got no
/// answer leaves the held list exactly as it was. Only a REFUSAL
/// ([DeviceRefused]) means the server did not act, so only a refusal licenses
/// "nothing was changed"; after [DeviceUnreachable] the outcome is unknown (the
/// server may have committed and the answer been lost), and a `refresh()` is
/// how a screen learns it.
///
/// The server answers 204 to a PATCH or a revoke of a device that is not the
/// caller's, does not exist or is already revoked, on purpose (it does not
/// say which). That is a success here too; the re-read is what shows whether
/// anything moved.
///
/// AN ADD-DEVICE ANSWER IS TWO CREDENTIALS, the token and the link: whoever
/// redeems one enrolls as this person (CANT-366's NO LEAK). This file hands
/// them to the caller in the [AddDeviceMinted] it returns and keeps no copy:
/// neither [DevicesApi] nor [DeviceBook] has a field for them, nothing here
/// logs, and it opens no store, journal or file. A failure carries no body and no decode error, because the generated
/// decoder's error for a malformed token QUOTES the token. What a caller does
/// with the value is the caller's to get right: it goes on screen and to the
/// clipboard the person asked for, never into storage, a log, a URL or the
/// outbox.
library;

import 'dart:async';
import 'dart:convert';

import 'package:catenary_wire/catenary_wire.dart';

import 'credential.dart';
import 'io_seams.dart';
import 'seams.dart';

/// What one device call came to.
sealed class DeviceResult<T> {
  const DeviceResult();
}

/// The server accepted it. [value] is what the call returns: the decoded list
/// for [DevicesApi.list], the count for [DevicesApi.revokeOthers], and null
/// for a 204.
final class DeviceDone<T> extends DeviceResult<T> {
  const DeviceDone(this.value);

  final T value;
}

/// The server answered and refused. [code] is the wire's `code` when the body
/// carried one, and null otherwise (the 400s carry only `error`).
final class DeviceRefused<T> extends DeviceResult<T> {
  const DeviceRefused(this.status, this.code);

  final int status;
  final String? code;
}

/// Nothing usable came back: no response, a timeout, a body that is not a
/// Catenary answer, a 5xx, or a credential the server refused even after the
/// refresh. Nothing is known about whether a mutation was made.
final class DeviceUnreachable<T> extends DeviceResult<T> {
  const DeviceUnreachable();
}

/// What `POST /devices/enrollment` came to. Its own type rather than a
/// [DeviceResult] because two answers need saying that no other device call
/// has: the route is not there, and not yet.
sealed class AddDeviceResult {
  const AddDeviceResult();
}

/// Minted. [enrollment] is the only copy there is: the server keeps the token's
/// hash alone. It replaced any unused enrollment token this person had. The
/// time left is [DeviceEnrollmentResponse.enrollmentExpiresAt]'s, never a
/// lifetime of the client's own.
///
/// NO `toString` of its own, here or on the wire type: one that printed a field
/// would put a credential into whatever logs this object.
final class AddDeviceMinted extends AddDeviceResult {
  const AddDeviceMinted(this.enrollment);

  final DeviceEnrollmentResponse enrollment;
}

/// `405` or `404`: this server does not offer it. A server with the feature off
/// answers 405 (its `PATCH /devices/{id}` pattern matches the path), as does a
/// server that predates the route, and a hop with no such path answers 404.
final class AddDeviceNotOffered extends AddDeviceResult {
  const AddDeviceNotOffered();
}

/// `429`: over the per-account limit. Nothing was minted, and a token minted
/// earlier still redeems. [retryAfterSec] is the server's wait, null when the
/// body did not carry one.
final class AddDeviceRateLimited extends AddDeviceResult {
  const AddDeviceRateLimited(this.retryAfterSec);

  final int? retryAfterSec;
}

/// The server answered and refused (403 is a bot). Nothing was minted.
final class AddDeviceRefused extends AddDeviceResult {
  const AddDeviceRefused(this.status, this.code);

  final int status;
  final String? code;
}

/// Nothing usable came back, on [DeviceUnreachable]'s terms. A token may have
/// been minted and lost on the way, replacing the previous one, so a screen
/// must not say an earlier link still works.
final class AddDeviceUnreachable extends AddDeviceResult {
  const AddDeviceUnreachable();
}

/// What an accept function returns for a 2xx it does not recognize.
const Object _unrecognized = Object();

final class DevicesApi {
  DevicesApi({
    required String baseUrl,
    required CredentialSeam credential,
    HttpFetch? fetch,
    this.timeout = const Duration(seconds: 15),
  })  : _base = baseUrl.replaceFirst(RegExp(r'/+$'), ''),
        _cred = credential,
        _fetch = fetch ?? ioHttpFetch;

  final String _base;
  final CredentialSeam _cred;
  final HttpFetch _fetch;
  final Duration timeout;

  /// `GET /devices`: the caller's own devices, oldest first, revoked ones
  /// included, and whether this server would let the caller add one
  /// (`can_add_device`, absent meaning no).
  Future<DeviceResult<DeviceListResponse>> list() =>
      _call('GET', '/devices', null, (status, json) => status == 200 ? DeviceListResponse.fromJson(json) : _unrecognized);

  /// `PATCH /devices/{id}` with only [name]: rename. The server bounds it as
  /// enrollment does (1 to 128 bytes) and answers 400 outside that.
  Future<DeviceResult<void>> rename(String deviceId, String name) => patch(deviceId, DevicePatchRequest(name: name));

  /// `PATCH /devices/{id}` with [kind] and/or [client]: what this install
  /// says it is, sent on launch. Self-reported and display-only.
  Future<DeviceResult<void>> report(String deviceId, {DeviceKind? kind, String? client}) {
    if (kind == DeviceKind.unknown) throw ArgumentError.value(kind, 'kind', 'unknown is a decoded sentinel and is never authored');
    return patch(deviceId, DevicePatchRequest(kind: kind?.wire, client: client));
  }

  /// `PATCH /devices/{id}` with any combination. At least one field must be
  /// set: the server answers 400 otherwise, so a call with none is a
  /// programming error and is not sent.
  Future<DeviceResult<void>> patch(String deviceId, DevicePatchRequest request) {
    if (request.name == null && request.kind == null && request.client == null) {
      throw ArgumentError('a device patch needs at least one of name, kind, client');
    }
    return _call('PATCH', '/devices/${Uri.encodeComponent(deviceId)}', request.toJson(), (status, _) => status == 204 ? null : _unrecognized);
  }

  /// `POST /devices/{id}/revoke`: revoke one of the caller's own devices.
  Future<DeviceResult<void>> revoke(String deviceId) =>
      _call('POST', '/devices/${Uri.encodeComponent(deviceId)}/revoke', null, (status, _) => status == 204 ? null : _unrecognized);

  /// `POST /devices/revoke-others`: sign out everywhere else. The value is how
  /// many the server revoked, which is informational: render the list from a
  /// re-read.
  Future<DeviceResult<int>> revokeOthers() => _call(
        'POST',
        '/devices/revoke-others',
        null,
        (status, json) => status == 200 ? DeviceRevokeOthersResponse.fromJson(json).revoked : _unrecognized,
      );

  /// `POST /devices/enrollment`: a token that enrolls one more device on the
  /// caller's own account. No body: the server takes the account and the
  /// minting device from the access token alone.
  ///
  /// A SUCCESS MINTS A REAL TOKEN AND REPLACES ANY UNUSED ONE, so this is sent
  /// for a person's tap and never to find out whether the route exists; that is
  /// `can_add_device` on [list]. The one repeat is the refresh-and-retry after
  /// Catenary's own 401, which minted nothing.
  Future<AddDeviceResult> addDevice() async {
    final res = await _exchange('POST', '/devices/enrollment', null);
    if (res == null) return const AddDeviceUnreachable();
    // By status alone, before the body is read: the mux's 405 is plain text.
    if (res.status == 404 || res.status == 405) return const AddDeviceNotOffered();
    if (res.status == 429) {
      int? wait;
      try {
        wait = ServerError.fromJson(jsonDecode(res.body)).retryAfterSec;
      } catch (_) {}
      return AddDeviceRateLimited(wait);
    }
    final json = _json(res.body);
    if (res.status == 200) {
      try {
        return AddDeviceMinted(DeviceEnrollmentResponse.fromJson(json));
      } catch (_) {
        // Dropped unread: the error can quote the token.
        return const AddDeviceUnreachable();
      }
    }
    if (res.status < 400 || res.status >= 500 || json is! Map) return const AddDeviceUnreachable();
    final code = json['code'];
    return AddDeviceRefused(res.status, code is String ? code : null);
  }

  /// One authenticated request and the refresh-and-retry a Catenary 401 earns.
  /// Null when nothing usable came back.
  Future<HttpAnswer?> _exchange(String method, String path, Map<String, dynamic>? body) async {
    var retried = false;
    while (true) {
      final Credential cred;
      final HttpAnswer res;
      try {
        cred = await _cred.current();
        final cancel = Completer<void>();
        final timer = Timer(timeout, () {
          if (!cancel.isCompleted) cancel.complete();
        });
        try {
          res = await Future.any([
            _fetch(HttpExchange(
              method: method,
              url: Uri.parse('$_base$path'),
              headers: {
                'Authorization': 'Bearer ${cred.accessToken}',
                if (body != null) 'Content-Type': 'application/json',
              },
              body: body == null ? null : jsonEncode(body),
              abort: cancel.future,
            )),
            cancel.future.then<HttpAnswer>((_) => throw TimeoutException('devices: no response')),
          ]);
        } finally {
          timer.cancel();
        }
      } catch (_) {
        return null;
      }
      if (isCatenaryUnauthorized(res.status, res.body)) {
        // The token may simply have expired: one refresh, one retry.
        if (retried || !await _cred.onSyncUnauthorized(cred)) return null;
        retried = true;
        continue;
      }
      return res;
    }
  }

  Object? _json(String body) {
    try {
      return jsonDecode(body);
    } on FormatException {
      return null;
    }
  }

  Future<DeviceResult<T>> _call<T>(
    String method,
    String path,
    Map<String, dynamic>? body,
    Object? Function(int status, Object? json) accept,
  ) async {
    final res = await _exchange(method, path, body);
    if (res == null) return DeviceUnreachable<T>();
    final json = _json(res.body);
    if (res.status >= 200 && res.status < 300) {
      try {
        final v = accept(res.status, json);
        return identical(v, _unrecognized) ? DeviceUnreachable<T>() : DeviceDone<T>(v as T);
      } catch (_) {
        return DeviceUnreachable<T>();
      }
    }
    // A hop's error page is not Catenary refusing: only a JSON object body
    // is read for a code, and a 5xx is never a refusal of this request.
    if (res.status >= 500 || json is! Map) return DeviceUnreachable<T>();
    final code = json['code'];
    return DeviceRefused<T>(res.status, code is String ? code : null);
  }
}

/// What a [DeviceBook] action came to.
sealed class DeviceAction {
  const DeviceAction();
}

/// The server accepted the action AND the re-read that followed it answered:
/// [devices] is what the book now holds, which is what a screen renders.
/// [revoked] is the server's own count for a revoke-others (null otherwise);
/// it is for a sentence, never for the list.
final class DeviceActionShown extends DeviceAction {
  const DeviceActionShown(this.devices, {this.revoked});

  final List<Device> devices;
  final int? revoked;
}

/// The call did not succeed (refused, or no usable answer), and the held list
/// is as it was. What that says about the server depends on [cause]: a
/// [DeviceRefused] means the server answered and did not act, so nothing was
/// changed; a [DeviceUnreachable] means the outcome is UNKNOWN, since a
/// timeout or a lost answer can follow a commit, and a screen must not claim
/// nothing changed: it calls [DeviceBook.refresh] to find out.
final class DeviceActionFailed extends DeviceAction {
  const DeviceActionFailed(this.cause);

  /// A [DeviceRefused] or [DeviceUnreachable].
  final DeviceResult<Object?> cause;
}

/// The server accepted the action but the re-read did not answer, so the held
/// list is as it was and is behind the server. A screen says the action went
/// through and the list could not be refreshed; it does not edit the list.
final class DeviceActionUnread extends DeviceAction {
  const DeviceActionUnread();
}

/// The device list a screen holds. Replaced only by a successful `GET
/// /devices`, never edited from a mutation's answer.
final class DeviceBook {
  DeviceBook(this._api);

  final DevicesApi _api;
  List<Device> _devices = const [];
  var _loaded = false;
  var _canAddDevice = false;
  // Reads are numbered as they start; a read that finishes after a later one
  // has started is older than what that one will hold, and is dropped, so
  // overlapping actions cannot leave a pre-mutation list held.
  var _started = 0;

  /// The list as last read, oldest first; empty until the first read.
  List<Device> get devices => _devices;

  /// False until a read has succeeded.
  bool get loaded => _loaded;

  /// Whether to offer the add-a-device control: the last list read said
  /// `can_add_device: true`. False until a read has succeeded, and each read
  /// replaces it, so one that omits the field withdraws an earlier true. A
  /// failed read leaves it as it was.
  bool get canAddDevice => _canAddDevice;

  /// Re-reads `GET /devices`. On any failure the held list is untouched.
  Future<DeviceAction> refresh() async {
    final n = ++_started;
    final r = await _api.list();
    if (r is DeviceDone<DeviceListResponse>) {
      final read = List<Device>.unmodifiable(r.value.devices);
      if (n == _started) {
        _devices = read;
        _canAddDevice = r.value.canAddDevice == true;
        _loaded = true;
      }
      return DeviceActionShown(read);
    }
    return DeviceActionFailed(r);
  }

  Future<DeviceAction> rename(String deviceId, String name) => _then(_api.rename(deviceId, name));

  Future<DeviceAction> report(String deviceId, {DeviceKind? kind, String? client}) => _then(_api.report(deviceId, kind: kind, client: client));

  Future<DeviceAction> revoke(String deviceId) => _then(_api.revoke(deviceId));

  Future<DeviceAction> revokeOthers() => _then(_api.revokeOthers());

  /// [DevicesApi.addDevice] for a screen that holds this book. The answer is
  /// handed back and not kept. A mint changes no row of the list (the new
  /// device appears when it redeems), so nothing is re-read, except after
  /// [AddDeviceNotOffered]: the held list is stale, so [canAddDevice] goes
  /// false at once, whether or not the re-read that follows answers, and a read
  /// still in flight from before cannot bring it back.
  Future<AddDeviceResult> addDevice() async {
    final r = await _api.addDevice();
    if (r is AddDeviceNotOffered) {
      _canAddDevice = false;
      await refresh();
    }
    return r;
  }

  Future<DeviceAction> _then(Future<DeviceResult<Object?>> call) async {
    final r = await call;
    if (r is! DeviceDone<Object?>) return DeviceActionFailed(r);
    final shown = await refresh();
    if (shown is! DeviceActionShown) return const DeviceActionUnread();
    final v = r.value;
    return DeviceActionShown(shown.devices, revoked: v is int ? v : null);
  }
}
