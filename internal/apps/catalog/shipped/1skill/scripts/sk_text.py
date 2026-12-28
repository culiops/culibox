"""Words a person or an agent wrote: what in them cannot be seen, how a quote is compared and a text cut, what an
edit of a skill would do, and the lines a suggestion carries when a box may be behind it."""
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


def one_line(s, limit):
    """s as one line with nothing that cannot be seen, at most limit characters."""
    drop = set(_unseen(s, "\n\t"))
    if drop:
        s = "".join(c if i not in drop else " " if c.isspace() else "" for i, c in enumerate(s))
    return cut(fold(s), limit).strip()


def quoted(quote, text):
    """The quote as it stands in text, word for word after folding both; "" when it does not, when it would start or
    end inside a character, or when it holds no letter or digit."""
    quote, text = fold(quote), fold(text)
    if not any(c.isalnum() for c in quote):
        return ""
    at = text.find(quote)
    while at >= 0:
        if not _inside(text, at) and not _inside(text, at + len(quote)):
            return quote
        at = text.find(quote, at + 1)
    return ""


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
# CuliBox's own check of a skill, and once more with what gets filled in taken out.
_INLINE_RE = re.compile(r"(?s)(?:^|[^0-9A-Za-z_])(!`(?:[^`]+`|[^`]*$))")
_FENCE_RE = re.compile(r"(```|~~~)[ \t]*!")
# The name in ${…} is bounded: a file of nothing but "${" must not take minutes to read.
_FILLED_RE = re.compile(r"\$(?:ARGUMENTS(?:\[\d+\])?|\d+|\{[^}!`\n]{0,200}\}|[A-Za-z_]\w*)")


def _commands(text):
    found = [m.group(1) for m in _INLINE_RE.finditer(text)]
    for m in _FENCE_RE.finditer(text):
        end = text.find(m.group(1), m.end())
        found.append(text[m.start():end if end >= 0 else len(text)])
    return found


def _loads(text):
    return _commands(text), _commands(_FILLED_RE.sub("", text)), text.count("!$")


def runs_a_command(before, after, changes):
    """Whether the changes would add or alter what runs while the skill loads."""
    return _loads(before) != _loads(after) or any(
        "!`" in c["new"] or "!$" in c["new"] or _FENCE_RE.search(c["new"]) for c in changes)


# What the person is told to look at.

_CODE_RE = re.compile(r"(?ms)^[ \t]*(```|~~~).*?(?:^[ \t]*\1[^\n]*$|\Z)|(`+)(?!`)[^\n]*?(?<!`)\2(?!`)")
_ADDRESS_RE = re.compile(r"(?i)\b[a-z][a-z0-9+.-]*://[^\s)\]>\"']+|\bwww\.[^\s)\]>]+|[\w.+-]+@[\w-]+\.[\w.-]+|"
                         r"\b(?:[a-z0-9-]+\.)+(?:com|org|net|io|dev|app|ai|co|vn|info)\b")
_PATH_RE = re.compile(r"(?:[\w.~-]+[/\\]|[/\\~][\w.])[\w./\\~-]*|\b[\w-]+\.(?:md|txt|sh|py|js|ts|go|rs|rb|json|ya?ml|"
                      r"toml|env|ini|cfg|conf|sql|html|css|xml|pem|key)\b")


def _code(s):
    return {m.group() for m in _CODE_RE.finditer(s)}


def marks(changes, text, tier, conflict):
    """The names of what a change does that the person should see. text is the skill the changes are made in, "" for
    a rule that is added."""
    spans = [m.span() for m in _CODE_RE.finditer(text)]
    found = set()
    for c in changes:
        old, new = c["old"], c["new"]
        if old and fold(old) not in fold(new):
            found.add("removes")
        at = text.find(old) if old else -1
        if (_code(new) - _code(old) or new.count("`") > old.count("`") or new.count("~~~") > old.count("~~~")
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
