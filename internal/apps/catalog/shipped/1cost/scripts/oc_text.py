"""Text that is safe to print: for report.md (markdown and HTML escaped, one line) and for a report.json title
(plain text, no control, format or separator character).

Every string an agent wrote or the cloud named (a service, a region, a usage type, a CloudTrail user) is data, never
markup: it goes through md_text before it reaches report.md, so it cannot forge a heading, a link or a tag.
"""
import re
import unicodedata

# What a line break, a tab or a separator becomes: a space.
_SPACES = ("Cc", "Zl", "Zp")
# What is dropped: format characters (zero-width, bidi, tag), lone surrogates, and code points this Python does not
# know. The last one is deliberate: Python 3.11's Unicode tables are older than Go's, so a character Go calls "Cf"
# can be "unassigned" here, and report.json's reader refuses a title with a single Cf in it.
_DROPPED = ("Cf", "Cs", "Cn")

_MD_SPECIAL = re.compile(r"([\\`*_\[\]()#<>!|~{}&@])")
# An address the renderer would turn into a link on its own: break it up. No word boundary: the renderer links one
# in the middle of a word too (xhttp://, Open_www., 1https://).
_BARE_URL = re.compile(r"(?i)((?:https?|ftp)):(?=//)")
_BARE_WWW = re.compile(r"(?i)(www)\.")
_LEADING_NUMBER = re.compile(r"^([0-9]+)\.")


def clean(value):
    """The text with no lone surrogate (a string that cannot be written as UTF-8 is what breaks a file or a row)."""
    return "".join(ch for ch in str(value) if not 0xD800 <= ord(ch) <= 0xDFFF)


def _line(value):
    """One line: breaks and separators are spaces, format characters are gone, runs of spaces are one."""
    out = []
    for ch in clean("" if value is None else value):
        category = unicodedata.category(ch)
        if category in _SPACES:
            out.append(" ")
        elif category != "Cf":
            out.append(ch)
    return " ".join("".join(out).split())


def md_text(value, limit=2000):
    """value as one line of markdown that renders as that text and nothing else.

    Newlines become spaces, the text is cut to `limit` characters, every markdown and HTML special character is
    escaped with a backslash (`\\ ` * _ [ ] ( ) # < > ! | ~ { } and also & and @), a web address is broken after
    its scheme, and a leading -, +, = or "1." (which would start a list or a heading) is escaped."""
    text = _line(value)[:max(limit, 0)].rstrip()
    text = _MD_SPECIAL.sub(r"\\\1", text)
    text = _BARE_URL.sub(r"\1\\:", text)
    text = _BARE_WWW.sub(r"\1\\.", text)
    text = _LEADING_NUMBER.sub(r"\1\\.", text)
    if text[:1] in ("-", "+", "="):
        text = "\\" + text
    return text


def plain(value, limit):
    """value as plain text of at most `limit` characters, with no control (Cc), format (Cf), line or paragraph
    separator (Zl, Zp) or lone-surrogate character. report.json's reader refuses a title that holds one."""
    out = []
    for ch in clean("" if value is None else value):
        category = unicodedata.category(ch)
        if category in _SPACES:
            out.append(" ")
        elif category not in _DROPPED:
            out.append(ch)
    return " ".join("".join(out).split())[:max(limit, 0)].rstrip()
