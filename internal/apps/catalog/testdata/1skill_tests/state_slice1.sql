-- The state file as slice 1 made it (scripts/sk_db.py at c4c9d3ee), empty. Never written again from newer code.
BEGIN TRANSACTION;
CREATE TABLE app_run(run_id text not null, key text not null, value text not null,
    primary key(run_id, key));
CREATE TABLE edit(
    tier text not null check(tier in ('host', 'box')), id text not null, lesson text not null, changes_json text not null, base_sha text not null,
    state text not null check(state in
        ('new', 'offered', 'no_effect', 'worse', 'folded', 'withdrawn', 'answered')),
    tries integer not null default 0, rewrites integer not null default 0 check(rewrites in (0, 1)),
    tries_json text not null default '', failed_answer text not null default '',
    marks_json text not null default '', conflict text not null default '', offered_at text not null default '',
    answer text not null default '', answered_at text not null default '', why text not null default '',
    box_text integer not null default 0 check(box_text in (0, 1)),
    target text not null default '', was_json text not null default '',
    primary key(tier, id), foreign key(tier, lesson) references lesson(tier, id));
CREATE TABLE evidence(
    tier text not null check(tier in ('host', 'box')), lesson text not null, line text, note text, quote text not null, how text not null,
    session text not null,
    check((line is null) <> (note is null)),
    foreign key(tier, lesson) references lesson(tier, id) on delete cascade,
    foreign key(tier, line) references line(tier, id) on delete cascade,
    foreign key(tier, note) references note(tier, id) on delete cascade);
CREATE TABLE lesson(
    tier text not null check(tier in ('host', 'box')), id text not null, skill text not null, lesson text not null, expected text not null,
    first_seen text not null, pending integer not null default 0, primary key(tier, id));
CREATE TABLE line(
    tier text not null check(tier in ('host', 'box')), id text not null, run text not null, how text not null, before text not null, text text not null,
    at text not null, mark text not null default '', covered integer not null default 0,
    primary key(tier, id), foreign key(tier, run) references run(tier, id) on delete cascade);
CREATE TABLE look(skill text not null, tier text not null check(tier in ('host', 'box')), last_look text not null default '',
    last_chosen text not null default '', unfinished integer not null default 0,
    stopped text not null default '', went_on text not null default '',
    primary key(skill, tier));
CREATE TABLE meta(key text primary key, value text not null);
INSERT INTO "meta" VALUES('schema_version','1');
CREATE TABLE note(
    tier text not null check(tier in ('host', 'box')), id text not null, name text not null, sha text not null, skill text not null, session text not null,
    text text not null, first_seen text not null, covered integer not null default 0,
    primary key(tier, id), unique(tier, skill, name, sha));
CREATE TABLE rule(n integer primary key, name text not null, body text not null,
    box_may_write integer not null default 0);
CREATE TABLE run(
    tier text not null check(tier in ('host', 'box')), id text not null, skill text not null, session text not null default '',
    start text not null default '', text_sha text not null default '', messages integer not null default 0,
    interrupts integer not null default 0, refused integer not null default 0,
    left_out integer not null default 0, unread integer not null default 0, covered integer not null default 0,
    primary key(tier, id));
CREATE TABLE skill(
    name text primary key, sha text not null default '', whose text not null default '',
    picked integer not null default 0, box_may_write integer not null default 0);
CREATE TABLE text(sha text not null, skill text not null, first_seen text not null,
    body text not null default '', primary key(skill, sha));
CREATE INDEX run_of_look on run(skill, tier, covered);
CREATE INDEX run_of_text on run(skill, text_sha);
CREATE INDEX line_of_run on line(tier, run);
CREATE INDEX note_of_look on note(skill, tier, covered);
CREATE INDEX lesson_of_look on lesson(skill, tier);
CREATE UNIQUE INDEX evidence_once on evidence(tier, lesson, ifnull(line, ''), ifnull(note, ''), quote);
CREATE INDEX evidence_of_line on evidence(tier, line);
CREATE INDEX evidence_of_note on evidence(tier, note);
CREATE INDEX edit_of_lesson on edit(tier, lesson);
CREATE TRIGGER edit_made after insert on edit begin update edit set box_text = 1 where tier = new.tier and id = new.id and (
    exists(select 1 from rule where box_may_write = 1) or exists(select 1 from lesson l
        join skill s on s.name = l.skill where l.tier = new.tier and l.id = new.lesson and s.box_may_write = 1)); end;
CREATE TRIGGER edit_remade after update of changes_json on edit begin update edit set box_text = 1 where tier = new.tier and id = new.id and (
    exists(select 1 from rule where box_may_write = 1) or exists(select 1 from lesson l
        join skill s on s.name = l.skill where l.tier = new.tier and l.id = new.lesson and s.box_may_write = 1)); end;
CREATE TRIGGER edit_reopened after update of state, base_sha on edit
    when (new.state = 'new' and old.state <> 'new') or new.base_sha <> old.base_sha begin update edit set box_text = 1 where tier = new.tier and id = new.id and (
    exists(select 1 from rule where box_may_write = 1) or exists(select 1 from lesson l
        join skill s on s.name = l.skill where l.tier = new.tier and l.id = new.lesson and s.box_may_write = 1)); end;
CREATE TRIGGER edit_kept before insert on edit
    when exists(select 1 from edit where tier = new.tier and id = new.id and box_text = 1)
    begin select raise(abort, 'a marked edit is never written over'); end;
COMMIT;
