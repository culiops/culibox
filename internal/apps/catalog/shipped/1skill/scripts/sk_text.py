"""Words a person or an agent wrote: what in them cannot be seen, how a quote is compared and a text cut, what an
edit of a skill would do, and the lines a suggestion carries when a box may be behind it."""
import functools
import itertools
import os
import re
import unicodedata

BOX_ONLY = "Seen only in boxes. A page an agent read may have written this."
BOX_TEXT = "A box may have written part of the text this was made from."


def warn(tier, box_text):
    """The warning of a finding, "" for none: what the edit's tier and box_text say. Only "host" is the Host."""
    return " ".join(line for line, holds in ((BOX_ONLY, tier != "host"), (BOX_TEXT, box_text)) if holds)


# What cannot be seen: the same code points as CuliBox refuses in the words of a finding (internal/hidden), written
# out, so that no version of Python's character tables changes the answer. Both are tested against one list.
_UNSEEN = ("0000-001F 007F-009F 00AD 034F 0600-0605 061C 06DD 070F 0890-0891 08E2 115F-1160 17B4-17B5 180B-180F "
           "200B-200F 2028-202E 2060-206F 2800 3164 FE00-FE0F FEFF FFA0 FFF0-FFFB 110BD 110CD 13430-1343F "
           "1BCA0-1BCA3 1D173-1D17A E0000-E0FFF")
_HALF = "D800-DFFF"  # half of a character, which is no text at all
# Extended_Pictographic: after one of these a variation selector U+FE0E or U+FE0F is part of the emoji.
_PICTOGRAPH = (
    "00A9 00AE 203C 2049 2122 2139 2194-2199 21A9-21AA 231A-231B 2328 23CF 23E9-23F3 23F8-23FA 24C2 25AA-25AB 25B6 "
    "25C0 25FB-25FE 2600-2604 260E 2611 2614-2615 2618 261D 2620 2622-2623 2626 262A 262E-262F 2638-263A 2640 2642 "
    "2648-2653 265F-2660 2663 2665-2666 2668 267B 267E-267F 2692-2697 2699 269B-269C 26A0-26A1 26A7 26AA-26AB "
    "26B0-26B1 26BD-26BE 26C4-26C5 26C8 26CE-26CF 26D1 26D3-26D4 26E9-26EA 26F0-26F5 26F7-26FA 26FD 2702 2705 "
    "2708-270D 270F 2712 2714 2716 271D 2721 2728 2733-2734 2744 2747 274C 274E 2753-2755 2757 2763-2764 2795-2797 "
    "27A1 27B0 27BF 2934-2935 2B05-2B07 2B1B-2B1C 2B50 2B55 3030 303D 3297 3299 1F004 1F02C-1F02F 1F094-1F09F "
    "1F0AF-1F0B0 1F0C0 1F0CF-1F0D0 1F0F6-1F0FF 1F170-1F171 1F17E-1F17F 1F18E 1F191-1F19A 1F1AE-1F1E5 1F201-1F20F "
    "1F21A 1F22F 1F232-1F23A 1F23C-1F23F 1F249-1F25F 1F266-1F321 1F324-1F393 1F396-1F397 1F399-1F39B 1F39E-1F3F0 "
    "1F3F3-1F3F5 1F3F7-1F3FA 1F400-1F4FD 1F4FF-1F53D 1F549-1F54E 1F550-1F567 1F56F-1F570 1F573-1F57A 1F587 "
    "1F58A-1F58D 1F590 1F595-1F596 1F5A4-1F5A5 1F5A8 1F5B1-1F5B2 1F5BC 1F5C2-1F5C4 1F5D1-1F5D3 1F5DC-1F5DE 1F5E1 "
    "1F5E3 1F5E8 1F5EF 1F5F3 1F5FA-1F64F 1F680-1F6C5 1F6CB-1F6D2 1F6D5-1F6E5 1F6E9 1F6EB-1F6F0 1F6F3-1F6FF "
    "1F7DA-1F7FF 1F80C-1F80F 1F848-1F84F 1F85A-1F85F 1F888-1F88F 1F8AE-1F8AF 1F8BC-1F8BF 1F8C2-1F8CF 1F8D9-1F8FF "
    "1F90C-1F93A 1F93C-1F945 1F947-1F9FF 1FA58-1FA5F 1FA6E-1FAFF 1FC00-1FFFD")


def _any_of(ranges):
    return re.compile("[%s]" % "".join("-".join("\\U%08x" % int(x, 16) for x in r.split("-")) for r in ranges.split()))


_UNSEEN_RE, _PICTOGRAPH_RE = _any_of(_UNSEEN + " " + _HALF), _any_of(_PICTOGRAPH)


def _unseen(s, allow):
    """The places of s that cannot be seen; the controls in allow pass."""
    for m in _UNSEEN_RE.finditer(s):
        c, at = m.group(), m.start()
        if c < "\x80" and c in allow:
            continue
        if c in "\ufe0e\ufe0f" and at and _PICTOGRAPH_RE.match(s[at - 1]):
            continue
        yield at


def hidden(s, allow=""):
    return next(_unseen(s, allow), None) is not None


def visible(s):
    """s without what cannot be seen; line breaks and tabs stay, and so does the selector of an emoji."""
    drop = set(_unseen(s, "\n\t"))
    return "".join(c for i, c in enumerate(s) if i not in drop) if drop else s


# Comparing and cutting.

def fold(s):
    """s in one Unicode form, with every run of white space as one space."""
    return " ".join(unicodedata.normalize("NFC", s).split())


def _regional(c):
    return "\U0001f1e6" <= c <= "\U0001f1ff"


def _inside(s, at):
    """Whether the place `at` of s is inside a character as a reader sees it."""
    if not 0 < at < len(s):
        return False
    before, after = s[at - 1], s[at]
    if unicodedata.category(after)[0] == "M" or "\u200d" in (before, after) or unicodedata.combining(before) == 9:
        return True  # a mark, a joiner, or a virama that joins two letters
    if "\U0001f3fb" <= after <= "\U0001f3ff":
        return True  # a skin tone
    flags = 0
    while flags < at and _regional(s[at - 1 - flags]):
        flags += 1
    return _regional(after) and flags % 2 == 1


def cut(s, limit):
    """At most limit characters of s, never cut inside one."""
    if len(s) <= limit:
        return s
    while limit and _inside(s, limit):
        limit -= 1
    return s[:limit]


def tail(s, limit):
    """At most limit characters of the end of s, with an ellipsis where the front is cut off; never cut inside one."""
    if len(s) <= limit:
        return s
    at = len(s) - limit + 1
    while _inside(s, at):
        at += 1
    return "\u2026" + s[at:].lstrip()


def one_line(s, limit):
    """s as one line with nothing that cannot be seen, at most limit characters."""
    drop = set(_unseen(s, "\n\t"))
    if drop:
        s = "".join(c if i not in drop else " " if c.isspace() else "" for i, c in enumerate(s))
    return cut(fold(s), limit).strip()


# A word of a script that writes spaces is not cut in a quote. A script without spaces shows no edge of a word.
_UNSPACED_RE = re.compile("[\u0e00-\u109f\u1780-\u17ff\u3040-\u30ff\u3400-\u4dbf\u4e00-\u9fff\uf900-\ufaff"
                          "\U00020000-\U0003ffff]")
_JOINERS = "'\u2019-\u2010\u2011"  # between two letters these are inside one word: don't, re-publish
# Enough to trace a lesson to what was meant: 2 words, or 8 characters, or the whole message. "ok" and "safe" are none
# of these, "bớt chữ" is two words. A character of a script without spaces counts as two.
QUOTE_WORDS, QUOTE_CHARS = 2, 8
# After an apostrophe an elided word begins the next one (l'agent), but not where the tail of an English word does.
_APOSTROPHES = "'\u2019"
_TAIL_RE = re.compile(r"(?i)(?:t|s|d|m|re|ve|ll)(?!\w)")


def _wordy(c):
    return unicodedata.category(c)[0] in "LMN" and not _UNSPACED_RE.match(c)


def _in_word(s, at, start):
    """Whether the place `at` of s is inside a word, for a quote that starts or ends there."""
    if not 0 < at < len(s):
        return False
    before, after = s[at - 1], s[at]
    if after in _JOINERS:
        return _wordy(before) and at + 1 < len(s) and _wordy(s[at + 1])
    if before in _JOINERS:
        if start and before in _APOSTROPHES and not _TAIL_RE.match(s, at):
            return False
        return _wordy(after) and at > 1 and _wordy(s[at - 2])
    return _wordy(before) and _wordy(after)


def _bare(s):
    """s without what stands around its first and last letter or number."""
    keep = [i for i, c in enumerate(s) if unicodedata.category(c)[0] in "LMN"]
    return s[keep[0]:keep[-1] + 1] if keep else ""


def quoted(quote, text):
    """The quote as it stands in text, word for word after folding both; "" when it does not, when it would start or
    end inside a word or a character, when it holds no letter or digit, or when it is not enough."""
    quote, text = fold(quote), fold(text)
    if not any(c.isalnum() for c in quote):
        return ""
    if (sum(any(c.isalnum() for c in word) for word in quote.split()) < QUOTE_WORDS
            and sum(2 if _UNSPACED_RE.match(c) else 1 for c in quote) < QUOTE_CHARS and _bare(quote) != _bare(text)):
        return ""
    at = text.find(quote)
    while at >= 0:
        ends = (at, True), (at + len(quote), False)
        if not any(_inside(text, place) or _in_word(text, place, start) for place, start in ends):
            return quote
        at = text.find(quote, at + 1)
    return ""


# Making a change.

class Refused(Exception):
    """Why an edit cannot be used, in the app's own words."""


def places(text, old):
    """Where old is in text, overlapping places too; no more than two are of use."""
    found, at = [], text.find(old)
    while at >= 0 and len(found) < 2:
        found.append(at)
        at = text.find(old, at + 1)
    return found


def spans_of(changes, text):
    """(start, end, new words) of each change in text, in the order of the text; Refused when they cannot be applied."""
    spans = []
    for c in changes:
        if not c["old"].strip():
            raise Refused("it has no old words")
        found = places(text, c["old"])
        if len(found) != 1:
            raise Refused("its old words are not in the skill exactly once")
        spans.append((found[0], found[0] + len(c["old"]), c["new"]))
    spans.sort()
    if any(b[0] < a[1] for a, b in zip(spans, spans[1:])):
        raise Refused("its changes overlap")
    return spans


def apply(text, spans):
    for a, b, new in reversed(spans):
        text = text[:a] + new + text[b:]
    return text


def made(changes, text):
    """text with the changes made in it; None when they cannot be."""
    try:
        return apply(text, spans_of(changes, text))
    except Refused:
        return None


# Whether words stand in a text.
#
# The same rule as CuliBox's findings.WordsStand (internal/apps/findings/apply.go), tested against one table of cases,
# internal/apps/findings/testdata/words_in.json: keep the two alike. Words can be parted from those they were put
# beside, by a second change after the same old words, so the whole new words are not all that can show them.
# Words can also have stood in the skill before: given the text they were made from (before), they count only where
# they stand more often than they did there.

def only_takes_out(old, new):
    """Whether new is old with words cut out of it and none put in."""
    if len(new) >= len(old):
        return False
    head = len(os.path.commonprefix([old, new]))
    tail = len(os.path.commonprefix([old[head:][::-1], new[head:][::-1]]))
    return new in old or head + tail == len(new)


def put_beside(old, new):
    """For words put around the old ones: each added part as (its words, whether it was put ahead of the old ones,
    whether a line break parts it from them). [] when new does not hold old, or when a part shows nothing: it has no
    line of its own and fewer than 3 words, which stand in any text."""
    at = 0 if new.startswith(old) else len(new) - len(old) if new.endswith(old) else new.find(old)
    if not old or at < 0:
        return []
    before, after = new[:at], new[at + len(old):]
    added = [(part.strip(), ahead, lines) for part, ahead, lines in
             ((before, True, before.endswith("\n") or old.startswith("\n")),
              (after, False, after.startswith("\n") or old.endswith("\n")))
             if part.strip()]
    return added if all(lines or len(part.split()) >= 3 for part, _, lines in added) else []


def stands_beside(old, new, body, before=""):
    """Whether each part put around the old words stands in body."""
    added = put_beside(old, new)
    return bool(added) and all(body.count(part) > before.count(part) for part, _, _ in added)


def stands(old, new, body, before=""):
    """Whether what one replacement put in stands in body; for one that only takes words out, whether the old ones are
    gone. False also when it cannot be told."""
    if only_takes_out(old, new):
        return old not in body
    return body.count(new) > before.count(new) or stands_beside(old, new, body, before)


def taken_beside(old, new, body, before):
    """stands_beside asked strictly, as what closes an open suggestion: whole lines are compared with whole lines, and
    a sentence counts only in a line that holds the old words too. When in doubt it stays open: a suggestion that is
    open a day too long costs nothing."""
    def held(text, part, ahead, lines):
        have = text.split("\n")
        if lines:
            wanted, have = [x.strip() for x in part.split("\n")], [x.strip() for x in have]
            return sum(have[i:i + len(wanted)] == wanted for i in range(len(have)))
        near = old.split("\n")[0 if ahead else -1]  # the line of the old words that the sentence was put in
        return sum(line.count(part) for line in have if near in line)

    added = put_beside(old, new)
    return bool(added) and all(held(body, *x) > held(before, *x) for x in added)


# Sentences.

_SENTENCE_RE = re.compile(r"(?<=[.!?\u2026])\s+|(?<=[\u3002\uff01\uff1f])")


def sentences(s):
    """The sentences of s, line by line, each folded."""
    parts = (fold(part) for line in s.split("\n") for part in _SENTENCE_RE.split(line))
    return [part for part in parts if part]


def holds_sentences(new, earlier):
    """Whether the sentences of `earlier` stand whole, one after another, in `new`, however lines break and whatever
    ends or capitalizes them."""
    held, sought = ([x.rstrip(".!?\u2026\u3002\uff01\uff1f ").casefold() for x in sentences(_LIST_MARK_RE.sub("", fold(s)))]
                    for s in (new, earlier))
    return bool(sought) and any(held[i:i + len(sought)] == sought for i in range(len(held)))


# Counting.

_NO_SPACES = "\u3040-\u30ff\u3400-\u4dbf\u4e00-\u9fff\uf900-\ufaff\U00020000-\U0003ffff"  # one character, one word
_WORD_RE = re.compile("[%s]|[^\\s%s]+" % (_NO_SPACES, _NO_SPACES))


def words(s):
    return len(_WORD_RE.findall(s))


def words_added(changes):
    """How many words the changes add; less than 0 for a shortening."""
    return sum(words(c["new"]) - words(c["old"]) for c in changes)


# The header of a skill, and commands.

def body_start(text):
    """Where the body of a SKILL.md begins: 0 with no header, None for a header that never closes. A line of exactly
    --- closes it; one with spaces around counts only when there is no such line. So whichever way an agent reads the
    file, no place of its header is taken for body."""
    lines = text.split("\n")
    if lines[0].strip() != "---":
        return 0
    loose, at = None, len(lines[0]) + 1
    for line in lines[1:]:
        at += len(line) + 1
        if line.rstrip("\r") == "---":
            return min(at, len(text))
        if loose is None and line.strip() == "---":
            loose = min(at, len(text))
    return loose


# The two forms of a command that runs while a skill loads: !`…`, and a block fenced with "!". Matched as widely as
# CuliBox's own rule for a skill of the Host (internal/bundle/hostlibrary.go): both are tested against one list.
_INLINE_RE = re.compile(r"(?s)(?<![0-9A-Za-z_])(?=(!`(?:[^`]+`|[^`]*$)))")  # each one, also inside another
_FENCE_RE = re.compile(r"(```|~~~)[ \t]*!")
_MARKERS = "\x00\ufffe\uffff"  # what an agent marks its work with and takes out at the end


def holds_marker(s):
    return any(c in s for c in _MARKERS)


# A "$" with all that may belong to its name. Whatever an agent fills in lies inside one of these, however it is nested
# and whatever names a skill declares.
_FILLED_RE = re.compile(r"\$[\w$\[\]{}.\-]+")
# A ${PREFIX_name} may be a value of the session, filled in without an argument, and CuliBox's rule reads the text once
# more without the agent's own. The app knows no agent's prefix, so it reads once for each prefix the text holds.
_SESSION_RE = re.compile(r"\$\{(user_config|[A-Za-z0-9]+_)[A-Za-z0-9_.\-]*\}")
_MOST_PREFIXES = 8  # a text with more is taken to run as a whole
_NESTED = 3  # a name with more "$" than this may still hold one after that many passes: it is not followed
# Filled in with nothing, with backquotes or with "!", a name completes a marker here. Each \x00 is a place of a name.
_BESIDE_RE = re.compile(r"!\x00|`\x00*`\x00*`[ \t]*\x00|~\x00*~\x00*~[ \t]*\x00")  # after a "!" or a fence
_BANG_RE = re.compile(r"(?<![`\x00])[`\x00]+[ \t]*!")  # before a "!"
_TWO_RUNS_RE = re.compile(r"[^`]*`+[^`]*`+")
_FENCE_MARK_RE = re.compile(r"```|~~~")
_NAME_FIRST_RE = re.compile(r"^([ \t>]*)\x00+(?=[ \t]*!)")  # a name that a value may make a fence of
_MOST_PLACES = 50  # beyond these the whole text is taken to run, so that reading it stays quick


def _commands(text):
    found = [m.group(1) for m in _INLINE_RE.finditer(text)]
    for m in _FENCE_RE.finditer(text):
        end = text.find(m.group(1), m.end())
        found.append(text[m.start():end if end >= 0 else len(text)])
    return found


def _value_opens(line):
    """Whether a value "!" at a name of this line would start a command: before the backquotes that open code, or in
    the line that opens a fence. Backquotes are paired from the left, so a name that ends a piece of code
    ("`git show $1`") is not one; with a piece left open, or closed by another number of backquotes, any name before a
    backquote counts. The same steps as the Go rule's."""
    runs, before, uneven, last = 0, False, False, 0
    for m in re.finditer("`+", line):
        if m.start() and line[m.start() - 1] == "\x00":
            if runs % 2 == 0:
                return True
            before = True
        n = len(m.group())
        uneven = uneven or runs % 2 == 1 and n != last
        runs, last = runs + 1, n
    if runs % 2 == 0:
        return before and uneven
    return before or last >= 3 and "\x00" in line[line.rindex("`"):]


def _reach(s, marked, at):
    """What may run from the place `at`: from the start of its line through the close of a fence that line may open,
    else through the second run of backquotes after `at`, or to the end of the text."""
    start, end = s.rfind("\n", 0, at) + 1, s.find("\n", at)
    end = len(s) if end < 0 else end
    # The line with each name as a value of one backquote, or of a fence where it begins the line.
    filled = re.sub("\x00+", "`", _NAME_FIRST_RE.sub(r"\1```", marked[start:end]))
    fence = _FENCE_MARK_RE.search(filled)
    if fence:
        close = s.find(fence.group(), end)
        stop = close + 3 if close >= 0 else len(s)
    else:
        m = _TWO_RUNS_RE.match(s, at)
        stop = m.end() if m else len(s)
    return s[start:stop]


def _beside(s, marked):
    """What may run where a name stands beside a marker, one for each such place."""
    for m in _BESIDE_RE.finditer(marked):
        yield _reach(s, marked, m.start())
    for m in _BANG_RE.finditer(marked):
        if "\x00" in m.group():
            yield _reach(s, marked, m.start())
    start = 0
    for line in marked.split("\n"):
        if "\x00" in line and _value_opens(line):
            yield _reach(s, marked, start + max(0, line.rfind("\x00", 0, line.rfind("`"))))
        start += len(line) + 1


def _hazards_in(text):
    found = _commands(text) + _commands(_FILLED_RE.sub("", text))  # a name may split a marker: ~$0~~!
    if any(m.group().count("$") > _NESTED for m in _FILLED_RE.finditer(text)):
        found.append(text)
    marked = _FILLED_RE.sub(lambda m: "\x00" * len(m.group()), text)  # the same places as in text
    beside = list(itertools.islice(_beside(text, marked), _MOST_PLACES + 1))
    return found + (beside if len(beside) <= _MOST_PLACES else [text])


def load_hazards(text):
    """What may run while a skill of this text loads, [] for nothing. Each entry holds what would run, so two texts
    with the same list run the same."""
    if holds_marker(text):  # an agent takes it for a name's place, and no header or body should hold one
        return [text]
    found, prefixes = _hazards_in(text), sorted({m.group(1) for m in _SESSION_RE.finditer(text)})
    if len(prefixes) > _MOST_PREFIXES:
        return found + [text]
    for prefix in prefixes:
        found += _hazards_in(_SESSION_RE.sub(lambda m: "" if m.group(1) in (prefix, "user_config") else m.group(), text))
    return found


@functools.lru_cache(maxsize=2)
def _hazards_before(text):
    """The same text is asked about for every lesson of a run: it is read once."""
    return load_hazards(text)


def runs_a_command(before, after, changes):
    """Whether the changes would add or alter what runs while the skill loads."""
    return _hazards_before(before) != load_hazards(after) or any(
        "!`" in c["new"] or "!$" in c["new"] or _FENCE_RE.search(c["new"]) for c in changes)


# What a rule for a rules file may be: words of one paragraph or one list item.

_IMPORT_RE = re.compile(r"@(?=\S)")  # an agent reads "@name" in its rules as a file to pull in
_QUOTE_OR_MARK = r"(?:>[ \t]*|(?:[-*+]|\d{1,9}[.)])[ \t]+)"
_HEADING_RE = re.compile(r"^[ \t]{0,3}%s{0,8}#{1,6}(?:[ \t]|$)" % _QUOTE_OR_MARK)
_BLOCK_RE = re.compile(r"^(?: {4}|\t)|^[ \t]*(?:>|\||```|~~~)")  # code, a quote, a table, a fence
_NEXT_RE = re.compile(r"^[ \t]*(?:(?:[-*+]|\d{1,9}[.)])(?:[ \t]|$)|>|\||```|~~~|=+[ \t]*$|-+[ \t]*$)|"
                      r"^[ \t]*([*_])(?:[ \t]*\1){2,}[ \t]*$")  # a second item, a block, or a line under a heading


def pulls_in(s):
    return _IMPORT_RE.search(s) is not None


def one_paragraph(s):
    lines = s.strip("\n").split("\n")
    return ("<!--" not in s and "-->" not in s and not _BLOCK_RE.match(lines[0])
            and all(line.strip() and not _HEADING_RE.match(line) for line in lines)
            and not any(_NEXT_RE.match(line) for line in lines[1:]))


# What the person is told to look at.

# Each repeat below is bounded or begins at one place only, so that reading a long text stays quick.
_CODE_RE = re.compile(r"(?ms)^[ \t]*(```|~~~).*?(?:^[ \t]*\1[^\n]*$|\Z)|(?<!`)(`{1,8})(?!`)[^\n]{0,400}?(?<!`)\2(?!`)")
_INDENTED_RE = re.compile(r"(?m)^(?: {4}|\t)[^\n]*")  # a line that markdown may show as code
# Endings of a domain, without those that file names and code use more (sh, md, py, in, it, to, so, is).
_DOMAINS = ("com|org|net|io|dev|app|ai|co|vn|info|xyz|biz|me|gg|tech|cloud|online|site|top|page|zip|mov|ru|cn|uk|de|fr|jp|"
            "nl|eu|us|ca|au|br|kr|tv|cc|ly|internal|local|lan|corp")
_ADDRESS_RE = re.compile(
    r"(?i)\b[a-z][a-z0-9+.-]{0,30}://[^\s)\]>\"']+|\bwww\.[^\s)\]>]+|[\w.+-]{1,64}@[\w-]{1,63}\.[\w.-]{1,100}|"
    r"\b(?:[a-z0-9-]{1,63}\.){1,8}(?:%s)\b|\blocalhost(?::\d{1,5})?\b|"
    r"\b(?:\d{1,3}\.){3}\d{1,3}(?::\d{1,5})?\b|"  # IPv4
    r"(?<![\w:])(?=[0-9a-f:]{0,40}?::|(?:[0-9a-f]{1,4}:){4})[0-9a-f:]{2,45}" % _DOMAINS)  # IPv6
_PATH_RE = re.compile(
    r"(?:[\w.~-]{1,100}[/\\]|[/\\~][\w.])[\w./\\~-]*|"
    r"\b[\w-]{1,100}\.(?:md|txt|sh|py|js|ts|go|rs|rb|json|ya?ml|toml|env|ini|cfg|conf|sql|html|css|xml|pem|key)\b|"
    r"(?<![\w.+-])@[\w~./\\-]{1,100}|"  # a name an agent may read as a file to pull in
    r"(?<![\w.)\]])\.[A-Za-z_][\w.-]{0,100}|"  # a file that starts with a dot
    r"\b(?:[Mm]akefile|Dockerfile|Containerfile|Rakefile|Gemfile|Procfile|Jenkinsfile|Vagrantfile|Brewfile|[Jj]ustfile|"
    r"CODEOWNERS|LICENSE)\b")


def _code(s):
    return {m.group() for m in _CODE_RE.finditer(s)} | set(_INDENTED_RE.findall(s))


def _kept_words(s):
    """The words of s, folded, with the punctuation aside: a mark of it ends a word as a space does."""
    bare = "".join(" " if c == "`" or unicodedata.category(c)[0] == "P" else c for c in fold(s))
    return _WORD_RE.findall(bare)


def _removes(old, new):
    """Whether the words of old no longer stand together and in their order in new: one taken out, or one put between
    two of them, can turn the meaning round."""
    had = _kept_words(old)
    if not had:
        return fold(old) not in fold(new)
    return "\0%s\0" % "\0".join(had) not in "\0%s\0" % "\0".join(_kept_words(new))


def marks(changes, text, tier, conflict):
    """The names of what a change does that the person should see. text is the skill the changes are made in, "" for
    a rule that is added."""
    spans = [m.span() for pattern in (_CODE_RE, _INDENTED_RE) for m in pattern.finditer(text)]
    found = set()
    for c in changes:
        old, new = c["old"], c["new"]
        if old and _removes(old, new):
            found.add("removes")
        at = text.find(old) if old else -1
        if (_code(new) - _code(old) or new.count("`") > old.count("`") or new.count("~~~") > old.count("~~~")
                or new.count("<!--") > old.count("<!--")  # words a reader of the page does not see
                or at >= 0 and any(a <= at and at + len(old) <= b for a, b in spans)):
            found.add("code")
        for name, pattern in (("address", _ADDRESS_RE), ("path", _PATH_RE)):
            if set(pattern.findall(new)) - set(pattern.findall(old)):
                found.add(name)
    if conflict:
        found.add("conflict")
    if tier != "host":
        found.add("box_only")
    return [m for m in ("removes", "conflict", "code", "address", "path", "box_only") if m in found]


_LIST_MARK_RE = re.compile(r"^(?:[-*+>#]+|\d+[.)]) *")


_ITEM_RE = re.compile(r"^[ \t]*(?:[-*+]|\d{1,9}[.)])[ \t]+")


def unlisted(line):
    """A line of a rules file as it is shown: without the mark of a list item."""
    return _ITEM_RE.sub("", line)


def rules_line(said, bodies):
    """The line of a rules file that `said` is, "" when none is: an agent may leave out a list's mark, or copy the
    "| " its copy of the file is marked with."""
    said = fold(said)
    if said.startswith("| "):
        said = said[2:]
    if not said:
        return ""
    for body in bodies:
        for line in body.splitlines():
            folded = fold(line)
            if said in (folded, _LIST_MARK_RE.sub("", folded)):
                return one_line(line, 180)  # a line of a finding holds 200, its first word included
    return ""
