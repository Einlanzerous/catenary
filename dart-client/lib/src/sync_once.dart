/// One catch-up over `/sync` with no socket: what a wake runs (CANT-52). No
/// dial and no outbox drain. It shares the journal and the refresh lock with a
/// foreground transport, which is the two-writer case the journal is built for.
///
/// It never wipes. A server whose log is behind the cursor is obligation 4,
/// decided on `ready`, and is the foreground transport's to act on.
library;

import 'dart:async';
import 'dart:convert';

import 'package:catenary_wire/catenary_wire.dart';

import 'credential.dart';
import 'faults.dart';
import 'io_seams.dart';
import 'journal.dart';
import 'seams.dart';
import 'sqlite_journal.dart';

/// Pages `/sync` into [journal] from its cursor until `has_more` is false.
/// True when it got there; false when this device may not ask right now or
/// [maxPages] ran out. Throws when a request or a write fails.
Future<bool> syncOnce({
  required String baseUrl,
  required CredentialSeam credential,
  required Journal journal,
  HttpFetch? fetch,
  Duration timeout = const Duration(seconds: 15),
  int maxPages = 200,
}) async {
  final send = fetch ?? ioHttpFetch;
  final base = Uri.parse(baseUrl.replaceFirst(RegExp(r'/+$'), ''));
  await credential.refreshIfDue();
  if (await credential.withholdSync()) return false;

  Future<SyncResponse> page(int after) async {
    var retried = false;
    while (true) {
      final cred = await credential.current();
      final cancel = Completer<void>();
      final timer = Timer(timeout, () {
        if (!cancel.isCompleted) cancel.complete();
      });
      final HttpAnswer res;
      try {
        res = await Future.any([
          send(HttpExchange(
            method: 'GET',
            url: base.replace(path: '${base.path}/sync', queryParameters: {'after': '$after'}),
            headers: {'Authorization': 'Bearer ${cred.accessToken}'},
            abort: cancel.future,
          )),
          cancel.future.then<HttpAnswer>((_) => throw TimeoutException('sync: no response')),
        ]);
      } finally {
        timer.cancel();
      }
      if (isCatenaryUnauthorized(res.status, res.body)) {
        credential.answered();
        if (!retried && await credential.onSyncUnauthorized(cred)) {
          retried = true;
          continue;
        }
        throw StateError('sync: 401 unauthorized');
      }
      if (res.status != 200) throw StateError('sync: HTTP ${res.status}');
      final decoded = SyncResponse.fromJson(jsonDecode(res.body));
      credential.answered();
      return decoded;
    }
  }

  int? next;
  var stale = 0;
  for (var i = 0; i < maxPages; i++) {
    final got = await page(next ?? journal.cursor ?? 0);
    try {
      await journal.applyPage(got, Faults.none);
    } on JournalStale {
      // Another context wiped the journal; the mirror has reloaded. Once.
      if (stale++ > 0) rethrow;
      next = null;
      continue;
    }
    if (!got.hasMore) return true;
    next = got.logSeq;
  }
  return false;
}
