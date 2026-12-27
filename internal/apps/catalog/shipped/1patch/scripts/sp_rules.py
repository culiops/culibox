"""What the steps agree on: a repository's status, the person's answers, what an alert is, and reading the state.

meta, each value JSON: covered (the repositories of this run), elsewhere (other projects', as CuliBox listed them),
missing (covered ones GitHub's App does not reach), owners ({lower name: {owner, status, since}}, only those not
asked with success), collected_at."""
import datetime
import hashlib
import json
from urllib.parse import quote

import sp_io
import sp_text
from sp_io import Unavailable

# A repository's status. Only OK says that its list of alerts was read to its end.
OK = "ok"
CUT = "cut"                # there were more alerts than are read
ALERTS_OFF = "alerts_off"
ARCHIVED = "archived"
UNREADABLE = "unreadable"  # GitHub or CuliBox says no
FAILED = "failed"          # no answer this run; the last list and its date stay

# The options of the question "is this on the internet?".
ON_INTERNET = "on_internet"
NOT_ON_INTERNET = "not_on_internet"

_LEVELS = {"low": 1, "medium": 2, "moderate": 2, "high": 3, "critical": 4}
# GitHub's name of an ecosystem -> the type in a package URL.
_PURL_TYPES = {"actions": "githubactions", "composer": "composer", "erlang": "hex", "go": "golang", "maven": "maven",
               "npm": "npm", "nuget": "nuget", "pip": "pypi", "pub": "pub", "rubygems": "gem", "rust": "cargo",
               "swift": "swift"}


def iso(seconds):
    return datetime.datetime.fromtimestamp(seconds, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def refusal(status, message):
    """The status of a repository GitHub did not answer with 200.

    "Dependabot alerts are disabled for this repository." is what GitHub says when they are turned off. The words for
    an archived repository are not checked against GitHub. This is the one place that reads them; what does not match
    is UNREADABLE, never OK."""
    if status >= 500:
        return FAILED
    said = message.lower()
    if status == 403 and "dependabot alerts" in said:
        if "disabled" in said:
            return ALERTS_OFF
        if "archived" in said:
            return ARCHIVED
    return UNREADABLE


def question_id(repo, signs):
    """The id of "is this on the internet?": another one only for another set of signs."""
    text = repo.lower() + "\n" + ",".join(sorted(signs))
    return "net-" + hashlib.sha256(text.encode("utf-8")).hexdigest()[:16]


def read_feedback():
    """{finding id: the person's latest answer}; {} when CuliBox gave no answers."""
    try:
        data = sp_io.read_input("_feedback", "feedback.json")
    except FileNotFoundError:
        return {}
    answers = {}
    listed = _dict(data).get("answers")
    for answer in listed if isinstance(listed, list) else []:  # newest first
        finding, said = _dict(answer).get("finding_id"), _dict(answer).get("answer")
        if isinstance(finding, str) and isinstance(said, str):
            answers.setdefault(finding, said)
    return answers


def _dict(value):
    return value if isinstance(value, dict) else {}


def _epss(value):
    """The probability of EPSS, 0 to 1, or None: GitHub's field has had more than one shape."""
    if isinstance(value, list):
        value = value[0] if value else None
    if isinstance(value, dict):
        value = value.get("percentage")
    if isinstance(value, bool) or not isinstance(value, (int, float, str)):
        return None
    try:
        number = float(value)
    except (ValueError, OverflowError):
        return None
    return number if 0 <= number <= 1 else None


def purl(ecosystem, package):
    """A package URL without a version; "" for an ecosystem it has no type for."""
    kind = _PURL_TYPES.get(ecosystem.lower())
    if not kind or not package:
        return ""
    if kind == "maven":
        package = package.replace(":", "/", 1)
    elif kind == "pypi":
        package = package.lower().replace("_", "-")
    return sp_text.clean("pkg:%s/%s" % (kind, "/".join(quote(p, safe="") for p in package.split("/"))))


def alerts(items):
    """GitHub's list -> ({number: a row of the alert table} of critical and high, how many are medium or low).

    Raises Unavailable for an entry without a number: leaving it out would read as one alert fewer."""
    listed, others = {}, set()
    for item in items:
        number = _dict(item).get("number")
        if type(number) is not int or not 0 < number < 1 << 62:
            raise Unavailable("GitHub listed an alert without a number")
        if item.get("state", "open") != "open":
            continue
        dependency = _dict(item.get("dependency"))
        advisory = _dict(item.get("security_advisory"))
        vulnerability = _dict(item.get("security_vulnerability"))
        level = max(_LEVELS.get(str(d.get("severity")).lower(), 0) for d in (vulnerability, advisory))
        if level in (1, 2):
            others.add(number)
            continue
        package = _dict(dependency.get("package")) or _dict(vulnerability.get("package"))
        name, ecosystem = sp_text.clean(package.get("name")), sp_text.clean(package.get("ecosystem"))
        ghsa = sp_text.clean(advisory.get("ghsa_id"))
        identifiers = advisory.get("identifiers")
        aliases = [advisory.get("cve_id")]
        aliases += [_dict(i).get("value") for i in identifiers] if isinstance(identifiers, list) else []
        aliases = [a for a in dict.fromkeys(sp_text.clean(a) for a in aliases) if a and a != ghsa][:20]
        listed[number] = {
            "number": number, "id": ghsa or (aliases[0] if aliases else ""), "aliases": json.dumps(aliases),
            "purl": purl(ecosystem, name), "package": name, "ecosystem": ecosystem,
            "manifest": sp_text.clean(dependency.get("manifest_path")),
            "affected": sp_text.clean(vulnerability.get("vulnerable_version_range")),
            "fixed": sp_text.clean(_dict(vulnerability.get("first_patched_version")).get("identifier")) or None,
            # A severity that is not known counts as high: as medium or low it would only be a number.
            "severity": "critical" if level == 4 else "high",
            "scope": sp_text.clean(dependency.get("scope")) or None,
            "epss": _epss(advisory.get("epss")),
        }
    return listed, len(others - listed.keys())


def get_meta(conn, name, default=None):
    row = conn.execute("select value from meta where key = ?", (name,)).fetchone()
    return default if row is None else json.loads(row[0])


def set_meta(conn, name, value):
    conn.execute("insert or replace into meta(key, value) values (?, ?)",
                 (name, json.dumps(value, ensure_ascii=False, sort_keys=True)))


def repos(conn):
    """The rows of the repositories the last collect covered, by name, those of other projects too (handled_by).

    A repository that left the connection keeps its row and its alerts, so go through this and not the table."""
    covered = {name.lower() for name in get_meta(conn, "covered", [])}
    cursor = conn.execute("select * from repo order by repo")
    names = [d[0] for d in cursor.description]
    return [row for row in (dict(zip(names, values)) for values in cursor) if row["repo"].lower() in covered]
