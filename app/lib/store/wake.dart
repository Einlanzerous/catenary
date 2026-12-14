// What a push wake does (CANT-52). The push carries nothing: this catches the
// journal up over /sync and posts a notification for what it finds there, so
// every word on a notification came from the server over TLS and none of it
// through Google. No socket is opened and the outbox is not drained.
//
// TWO MARKS, both a `log_seq`, in one small file beside the address:
// `seen` is what the app held when it last left the foreground, and
// `notified` what a notification has already covered. Neither is the journal's
// cursor, which a live frame does not move, so a message the socket delivered
// is served again by /sync and would otherwise be announced twice.
//
// NO FLUTTER. The notification is a seam, so this runs in a plain test.

import 'dart:io';
import 'dart:isolate';
import 'dart:math';

import 'package:catenary_client/catenary_client.dart';
import 'package:catenary_wire/catenary_wire.dart' as wire;

import 'address.dart';
import 'session.dart';

/// One conversation with something new in it.
final class Notice {
  const Notice({required this.conversationId, required this.title, required this.count});

  final String conversationId;

  /// The room's name, or the other person's in a direct.
  final String title;

  /// Unread messages from other people since the app was last looked at.
  final int count;

  String get body => count == 1 ? 'New message' : '$count new messages';
}

abstract interface class Notifier {
  /// Shows [notice], replacing what its conversation already shows.
  Future<void> show(Notice notice);

  Future<void> cancel(String conversationId);
}

final class WakeMarks {
  const WakeMarks({required this.notified, required this.seen});

  final int notified;
  final int seen;
}

const wakeMarksFileName = 'wake-marks';

/// The marks of [userId], or null: no file, a malformed one, or another
/// account's.
WakeMarks? readWakeMarks(String directory, String userId) {
  try {
    final f = File('$directory/$wakeMarksFileName');
    if (!f.existsSync()) return null;
    final parts = f.readAsStringSync().trim().split(' ');
    if (parts.length != 3 || parts[0] != userId) return null;
    final notified = int.tryParse(parts[1]);
    final seen = int.tryParse(parts[2]);
    return notified == null || seen == null ? null : WakeMarks(notified: notified, seen: seen);
  } on FileSystemException {
    return null;
  }
}

void writeWakeMarks(String directory, String userId, WakeMarks marks) {
  try {
    final target = File('$directory/$wakeMarksFileName');
    // A name per writer: the UI isolate and a wake's both write this file, and
    // sharing one staging file would lose whichever renamed second.
    final tmp = File('${target.path}.${Isolate.current.hashCode}.tmp')..writeAsStringSync('$userId ${marks.notified} ${marks.seen}\n', flush: true);
    tmp.renameSync(target.path);
  } on FileSystemException {
    // At worst one notification is repeated.
  }
}

int maxLogSeq(Iterable<wire.Message> messages) => messages.fold(0, (m, x) => max(m, x.logSeq));

/// The app is leaving the foreground: everything it holds has been on offer.
void markSeen(String directory, String userId, Iterable<wire.Message> held) {
  final old = readWakeMarks(directory, userId);
  final top = maxLogSeq(held);
  writeWakeMarks(directory, userId, WakeMarks(notified: max(old?.notified ?? 0, top), seen: max(old?.seen ?? 0, top)));
}

/// The conversations that have an unread message no notification has covered.
/// UNREAD IS THE SERVER'S (`first_unread_seq`), so one read on another device
/// is not announced here; your own messages never count; a muted conversation
/// is never announced.
List<Notice> noticesFor({
  required Iterable<wire.Conversation> conversations,
  required Iterable<wire.Message> messages,
  required Map<String, wire.User> users,
  required String me,
  required WakeMarks marks,
}) {
  final notices = <Notice>[];
  for (final c in conversations) {
    final from = c.firstUnreadSeq;
    if (from == null || (c.muted ?? false)) continue;
    final unread = [
      for (final m in messages)
        if (m.conversationId == c.id && m.seq >= from && m.authorId != me && m.logSeq > marks.seen && !(m.deleted ?? false)) m,
    ];
    if (!unread.any((m) => m.logSeq > marks.notified)) continue;
    final other = c.kind == wire.ConversationKind.direct ? users[c.otherMemberId] : null;
    notices.add(Notice(conversationId: c.id, title: other?.name ?? c.name, count: unread.length));
  }
  return notices;
}

/// One wake, in a process that may hold nothing: the address, the credential
/// and the journal are read from [directory] each time. Does nothing on a
/// device that is not enrolled. Throws when the server cannot be reached; the
/// next wake, or the next launch, catches up.
Future<void> runWake({
  required String directory,
  required Notifier notifier,
  HttpFetch? fetch,
  Logger logger = const SilentLogger(),
}) async {
  final address = readAddress(directory);
  if (address == null) return;
  final cleanup = <void Function()>[];
  try {
    final credentials = SqliteCredentialStore.open('$directory/$journalFileName');
    cleanup.add(credentials.close);
    final held = await credentials.read();
    if (held == null) return;
    final locks = SqliteLocks(directory);
    cleanup.add(locks.close);
    final journal = SqliteJournal.open('$directory/$journalFileName');
    cleanup.add(journal.close);
    await journal.claim(held.userId);
    final me = held.userId;
    final top = maxLogSeq(journal.snapshot().messages);
    final marks = readWakeMarks(directory, me) ?? WakeMarks(notified: top, seen: top);

    await syncOnce(
      baseUrl: address,
      credential: RefreshingCredential(baseUrl: address, store: credentials, lock: locks.call, logger: logger, fetch: fetch),
      journal: journal,
      fetch: fetch,
    );

    final after = journal.snapshot();
    // Read on another device since it was announced: take it down.
    for (final c in after.conversations) {
      if (c.firstUnreadSeq == null) await notifier.cancel(c.id);
    }
    for (final notice in noticesFor(
      conversations: after.conversations,
      messages: after.messages,
      users: {for (final u in after.users) u.id: u},
      me: me,
      marks: marks,
    )) {
      await notifier.show(notice);
    }
    // Read again: the app may have been opened and left while this ran.
    final now = readWakeMarks(directory, me);
    writeWakeMarks(directory, me,
        WakeMarks(notified: max(now?.notified ?? 0, maxLogSeq(after.messages)), seen: max(now?.seen ?? 0, marks.seen)));
  } finally {
    for (final c in cleanup.reversed) {
      c();
    }
  }
}
