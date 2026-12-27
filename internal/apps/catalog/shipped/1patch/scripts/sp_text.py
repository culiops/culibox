"""The app's name, and how text from strangers is made plain."""
import unicodedata

APP = "1patch"

# Control and format characters (zero width, bidirectional), line and paragraph separators, and lone
# surrogates, which neither the state file nor a result takes.
_DROPPED = ("Cc", "Cf", "Zl", "Zp", "Cs")
# The format characters that Python 3.11 does not know yet. Named, not "all it does not know": that takes new letters
# and emoji too, and two folders would become one.
_NEW_FORMAT = frozenset(map(chr, range(0x13439, 0x13440)))


def clean(value, limit=200):
    """value without those characters, at most limit long; "" when it is not text."""
    if not isinstance(value, str):
        return ""
    return "".join(c for c in value if unicodedata.category(c) not in _DROPPED and c not in _NEW_FORMAT)[:limit]
