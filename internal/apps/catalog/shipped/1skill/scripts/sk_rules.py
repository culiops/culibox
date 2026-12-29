"""The numbers the steps agree on, in one place. The money and the minutes of the agent steps are in app.yaml;
how much of a run CuliBox records (20 messages, 700 characters of the agent before each) is CuliBox's."""

# When a look (a skill on one side, host or box) is due: this many new runs or a new saved note, and this many
# days since the last look ended.
NEW_RUNS = 5
LOOK_DAYS = 7
# The days are counted in seconds, less three hours: a look ends some time after the daily run started (the agent
# steps alone may take 105 minutes), and in the week the clocks go forward the next run comes an hour sooner, so the
# run a week later would be early and the look would wait an eighth day. Three hours covers both, and is far from
# making 6 days enough.
LOOK_SLACK = 3 * 3600
# A look chosen this many times in a row without getting to its end waits LOOK_DAYS from the last try each time.
MAX_UNFINISHED = 3
# A look whose side was not all read, because CuliBox's time for reading ran out, is due again as soon as there is
# anything new, without the runs and the days above; this many in a row, then the days count again.
MAX_LATE = 3
# A test that ended without enough scores is tried again until this many such tests; an edit that changed nothing
# or made things worse is written again this many times.
MAX_TRIES = 3
MAX_REWRITES = 1
# A suggestion that a changed skill closed sends its lesson back for new words this many times, until the person says
# it again. Without an end, a skill that changes every day would be paid for every day.
MAX_REOPENED = 2

MAX_OPEN = 3       # open suggestions per skill
MAX_CHANGES = 4    # replacements per lesson
SITUATIONS = 5     # made-up situations an edit is tried on
NORMAL = 2         # and normal ones, which must not get worse
MIN_SCORED = 4     # with fewer scored situations an edit is not tested
BETTER = 3         # offered: the changed text did better in this many, and no normal case went from yes to no
WORSE = 2          # never offered: it did worse in this many
TYPED_CHARS = 1000  # a longer message is most often a paste: it supports, and never carries a suggestion alone
MAX_LESSONS = 40   # lessons taken from one answer of `read`
MAX_JUDGED = 12    # lessons `suggest` is asked about at once
USED_SINCE = 8     # the used suggestions looked at to explain a changed text, the newest ones
MAX_EVIDENCE = 20  # quotes, and notes, taken for one lesson of an answer
RULE_WORDS = 60    # a rule for the project's rules file, and the characters for a script without spaces
RULE_CHARS = 600
CHANGE_CHARS = 4000  # CuliBox's limits of a finding: the old and the new words of a change, and a target's name
TARGET_CHARS = 80

STOP_AFTER = 10    # suggestions offered with none used: that side is not looked at until the person says go on

KEEP_DAYS = 90     # what a person said is kept this long, longer only while an open suggestion uses it
# Far above what a person says in 90 days: only invented records reach these, and they cannot grow the state
# without end. Per skill and side.
MAX_LINES = 5000
MAX_RUNS = 5000
TEXT_BODIES = 10   # versions of a skill whose text is kept

# What `read` is given: an agent reads about 25,000 tokens a call.
WORDS_FILES = 6
WORDS_FILE_BYTES = 40 << 10  # also the most known.json holds
