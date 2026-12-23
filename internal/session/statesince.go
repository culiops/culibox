package session

import (
	"context"
	"time"
)

// When a listed session's state changed (Info.StateSince), so a row can say how
// old it is. Kept in memory only, and absent whenever it is not really known: no
// age is better than a wrong one.

// stateSettle: after a re-attach our own repaint can read as work, so no change
// seen this soon gets a time.
const stateSettle = 30 * time.Second

// stateWord is the state whose age is shown, one word per listed session.
func stateWord(in Info) string {
	switch {
	case in.Exited:
		return "exited"
	case in.Attention != "":
		return in.Attention
	}
	return in.Activity
}

// voidsDone reports that in shows the agent moved on from its last finished
// turn. A sign-in or a locked store that merely covers a finished turn does not,
// so uncovering it brings the old time back. Work going on under such a cover
// does, though the word stays "block".
func voidsDone(in Info) bool {
	w := stateWord(in)
	return in.Activity == "working" || w == "background" || (w == "block" && in.Need == "ask")
}

// stampState records that word was read for s and returns when s entered it,
// zero when that is not known. sampled is when the reading began and now is the
// current time: a reading begun before the last recorded one may be older than
// it (two Lists overlap), so it records nothing.
func (s *Session) stampState(word string, voidDone bool, sampled, now time.Time) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sampled.Before(s.stateSeenAt) {
		if word == s.stateWord {
			return s.stateSince
		}
		return time.Time{}
	}
	if word != s.stateWord {
		s.stateSince = s.enteredLocked(word, now)
		s.stateWord = word
		if word == "done" {
			s.hasDone, s.doneSince = true, s.stateSince
		}
	}
	// An unknown finish time is remembered as such (hasDone with a zero time).
	if voidDone {
		s.hasDone, s.doneSince = false, time.Time{}
	}
	s.stateSeenAt = now
	return s.stateSince
}

// enteredLocked is when s, last seen in another state, entered word. s.mu held.
func (s *Session) enteredLocked(word string, now time.Time) time.Time {
	switch {
	case word == "exited":
		if s.exitGuessed {
			return time.Time{}
		}
		return s.exitAt
	case s.stateWord == "": // first sight
		if s.restored {
			return time.Time{}
		}
		return s.Created
	case now.Before(s.settleUntil):
		return time.Time{}
	case word == "done" && s.hasDone:
		return s.doneSince
	}
	t := s.lastActivityAt
	if word == "working" {
		t = s.workStart
	}
	// The change happened between the last reading and this one.
	if t.Before(s.stateSeenAt) {
		return s.stateSeenAt
	}
	if t.After(now) {
		return now
	}
	return t
}

// WatchStates lists the sessions whenever nothing else has for every, so a state
// change is timed with no browser open (a hidden tab stops polling). It blocks
// until ctx is done; run it in its own goroutine. It waits from the end of the
// last List, so beats never pile up.
func (m *Manager) WatchStates(ctx context.Context, every time.Duration) {
	for ctx.Err() == nil {
		var wait time.Duration
		if last := m.listedAt.Load(); last != nil {
			wait = every - time.Since(*last)
		}
		if wait <= 0 {
			m.List()
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
