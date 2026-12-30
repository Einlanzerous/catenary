/// The read-mark rule, pure (CANT-455): first unread, the badge, the mark and
/// where the "N NEW" rule sits, from a conversation's record and the messages
/// held. No clock, no timer, no transport — ReadMarks (read_marks.dart) holds
/// the state and decides when.
///
/// schema/vectors/read-mark.json DEFINES THE RULE and its `note` is the text
/// of it; the numbers below are its. Nothing here defines a case.
library;

import 'package:catenary_wire/catenary_wire.dart';

/// How long a message is on screen and in front before it is seen (rule 3).
const readDwellMs = 1000;

/// At most one `read` per conversation in this long (rule 6).
const readSendGapMs = 2000;

/// A conversation's held messages: author by `seq`. `seq` is per conversation
/// and dense, so the keys say what is missing.
typedef HeldSeqs = Map<int, Uuid>;

/// The "N NEW" rule: it sits above the message holding [before] and says
/// [count].
final class NewRule {
  const NewRule({required this.before, required this.count});

  final int before;
  final int count;

  @override
  bool operator ==(Object other) => other is NewRule && other.before == before && other.count == count;

  @override
  int get hashCode => Object.hash(before, count);

  @override
  String toString() => 'NewRule(before: $before, count: $count)';
}

/// Rule 1: the record's `first_unread_seq`, and when that is absent the first
/// held message from somebody else above `head_seq`; null for neither.
int? firstUnread(Conversation record, HeldSeqs held, Uuid me) {
  final marker = record.firstUnreadSeq;
  if (marker != null) return marker;
  int? first;
  for (final MapEntry(key: seq, value: author) in held.entries) {
    if (author != me && seq > record.headSeq && (first == null || seq < first)) first = seq;
  }
  return first;
}

/// Rule 2: held messages from others at or above `first` and above `reached`
/// (the highest `up_to_seq` this process has reached, sent or not).
int unreadCount(int? first, int? reached, HeldSeqs held, Uuid me) {
  if (first == null) return 0;
  var n = 0;
  for (final MapEntry(key: seq, value: author) in held.entries) {
    if (author != me && seq >= first && seq > (reached ?? 0)) n++;
  }
  return n;
}

/// Rule 4: the highest seen seq, cut back to the end of the unbroken run of
/// held seqs from the record's marker (or `head_seq + 1`). Null where that is
/// not a new mark: no run, below `first`, or not above `reached`.
int? nextMark({
  required Conversation record,
  required HeldSeqs held,
  required Uuid me,
  required int? highestSeen,
  required int? reached,
}) {
  final first = firstUnread(record, held, me);
  if (first == null || highestSeen == null) return null;
  final start = record.firstUnreadSeq ?? record.headSeq + 1;
  if (!held.containsKey(start)) return null;
  var end = start;
  while (end < highestSeen && held.containsKey(end + 1)) {
    end++;
  }
  final mark = end < highestSeen ? end : highestSeen;
  if (mark < first || mark <= (reached ?? 0)) return null;
  return mark;
}

/// Rule 8's computation: above the first held message from somebody else at or
/// after `first`, counting them all. Never from the mark reached. Null where
/// there is none, and then whatever is drawn stays.
NewRule? newRuleOver(int? first, HeldSeqs held, Uuid me) {
  if (first == null) return null;
  int? before;
  var count = 0;
  for (final MapEntry(key: seq, value: author) in held.entries) {
    if (author == me || seq < first) continue;
    count++;
    if (before == null || seq < before) before = seq;
  }
  return before == null ? null : NewRule(before: before, count: count);
}
