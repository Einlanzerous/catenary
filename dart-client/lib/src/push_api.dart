/// Telling the server where to wake this device (CANT-51, CANT-52):
/// `PUT /push-token`, over the credential the transport refreshes. The body is
/// the generated encoder's.
library;

import 'dart:async';
import 'dart:convert';

import 'package:catenary_wire/catenary_wire.dart';

import 'credential.dart';
import 'io_seams.dart';
import 'seams.dart';

/// What a registration came to.
enum PushRegistered {
  /// The server holds the token for this device.
  done,

  /// The server has no push configured (it has no such route).
  off,

  /// No usable answer. The next launch registers again.
  failed,
}

final class PushApi {
  PushApi({
    required String baseUrl,
    required CredentialSeam credential,
    HttpFetch? fetch,
    this.timeout = const Duration(seconds: 15),
  })  : _url = Uri.parse('${baseUrl.replaceFirst(RegExp(r'/+$'), '')}/push-token'),
        _cred = credential,
        _fetch = fetch ?? ioHttpFetch;

  final Uri _url;
  final CredentialSeam _cred;
  final HttpFetch _fetch;
  final Duration timeout;

  /// Registers [token] for the calling device, replacing what it had. Never
  /// throws, and never logs the token.
  Future<PushRegistered> register(String token) async {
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
              method: 'PUT',
              url: _url,
              headers: {'Authorization': 'Bearer ${cred.accessToken}', 'Content-Type': 'application/json'},
              body: jsonEncode(PushTokenRequest(token: token).toJson()),
              abort: cancel.future,
            )),
            cancel.future.then<HttpAnswer>((_) => throw TimeoutException('push: no response')),
          ]);
        } finally {
          timer.cancel();
        }
      } catch (_) {
        return PushRegistered.failed;
      }
      if (isCatenaryUnauthorized(res.status, res.body)) {
        if (retried || !await _cred.onSyncUnauthorized(cred)) return PushRegistered.failed;
        retried = true;
        continue;
      }
      return switch (res.status) {
        204 => PushRegistered.done,
        404 => PushRegistered.off,
        _ => PushRegistered.failed,
      };
    }
  }
}
