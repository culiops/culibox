package main

import (
	"context"
	"errors"
	"net/url"

	chat "github.com/culiops/culibox/internal/channel" // main has a variable channel
	"github.com/culiops/culibox/internal/session"
)

// remoteSessions is the part of *session.Manager that a chat channel needs.
type remoteSessions interface {
	RemoteWaits() []session.RemoteWait
	RemoteRead(id, prompt string) (session.RemoteContent, error)
	RemoteAnswer(ctx context.Context, id, prompt string, a session.RemoteAnswer) (receipt string, err error)
	RemoteArrived(id, prompt, receipt string) bool
}

// channelSessions tells which agent sessions wait and takes the answers to them.
// It only puts one side's words into the other's types: what a session accepts
// is decided in internal/session, who may answer in internal/channel.
type channelSessions struct{ m remoteSessions }

// channelNotes say what else is in a session's way, by session.RemoteWait.Need.
var channelNotes = map[string]string{
	"sso":          "Its AWS sign-in has expired: sign in again in CuliBox.",
	"store_locked": "The encrypted store is locked: unlock it in CuliBox.",
	"login":        "Its agent is not signed in: open CuliBox.",
}

func (s channelSessions) Name() string { return "sessions" }

func (s channelSessions) Entries() []chat.Entry {
	waits := s.m.RemoteWaits()
	out := make([]chat.Entry, 0, len(waits))
	for _, w := range waits {
		title := w.Name
		if title == "" {
			title = w.ID
		}
		out = append(out, chat.Entry{
			Ref: w.ID, Prompt: w.Prompt, Kind: chat.Kind(w.Kind), Project: w.Project, Title: title,
			// The sessions of one box can read each other's conversation.
			Host: w.Host, Group: w.Box, Since: w.Since, Note: channelNotes[w.Need],
			Path: "/#session=" + url.QueryEscape(w.ID),
			Can:  chat.Can{Text: w.Text, Choose: w.Choose, Deny: w.Deny, Allow: w.Allow},
		})
	}
	return out
}

func (s channelSessions) Read(ref, prompt string) (chat.Content, error) {
	c, err := s.m.RemoteRead(ref, prompt)
	if err != nil {
		return chat.Content{}, channelSessionErr(err)
	}
	out := chat.Content{Text: c.Text, Command: c.Command}
	for _, q := range c.Questions {
		cq := chat.Question{Text: q.Text, Multi: q.Multi}
		for _, o := range q.Options {
			cq.Options = append(cq.Options, chat.Option{Label: o.Label, Description: o.Description})
		}
		out.Questions = append(out.Questions, cq)
	}
	return out, nil
}

func (s channelSessions) Answer(ctx context.Context, ref, prompt string, a chat.Answer) (string, error) {
	in := session.RemoteAnswer{Text: a.Text, Verdict: a.Verdict, Command: a.Command}
	for _, p := range a.Picks {
		in.Picks = append(in.Picks, session.RemotePick{Options: p.Options, Own: p.Own})
	}
	receipt, err := s.m.RemoteAnswer(ctx, ref, prompt, in)
	return receipt, channelSessionErr(err)
}

func (s channelSessions) Arrived(ref, prompt, receipt string) bool {
	return s.m.RemoteArrived(ref, prompt, receipt)
}

// channelSessionErr is a session's refusal as the core knows it. Any other error
// stays what it is: the core takes the session as touched then.
func channelSessionErr(err error) error {
	var no *session.RemoteRefusal
	switch {
	case errors.Is(err, session.ErrRemoteGone):
		return chat.ErrGone
	case errors.As(err, &no):
		return &chat.Refusal{Reason: no.Reason, Touched: no.Touched}
	}
	return err
}
