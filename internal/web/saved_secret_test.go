package web

import (
	"strings"
	"testing"
)

func TestTextLooksSecret(t *testing.T) {
	long := strings.Repeat("aB3", 14)
	for _, s := range []string{
		"psql postgres://app:hunter2@db/x", "git clone https://" + "tok123@example.com/r.git",
		"curl -H 'Authorization: Bearer abc123' x", `{"Authorization": "Bearer abc123"}`, "curl -H authorization:bearer\tabc x",
		"curl -H 'Authorization: Basic abc123'",
		"API_TOKEN=abc ./run", "export DB_PASS='abc'", `my_secret = "abc"`, "MYSQL_PWD=abc mysql", "STRIPE_API_KEY=abc", "TOKEN=abc x",
		"use hf_" + long, "npm_" + long[:36], "glsa_" + long, "x=hf_" + long,
		"API_TOKEN=${A}abc", "password=$PW-x", "API_TOKEN=${PW:-abc}", "https://${U}:abc@example.com",
		"API_TOKEN=$(curl -H 'Authorization: Bearer abc123' x)", "password: hunter2",
	} {
		if !textLooksSecret(s) {
			t.Errorf("missed: %q", s)
		}
	}
	for _, s := range []string{
		"API_TOKEN=$PW ./run", `DB_PASS="$PW" x`, "DB_PASS=${PW}; x", "password=$PW", `password: "${PW}"`, `{"password":"$PW"}`,
		"mysql --password=$PW --host x", "curl -H \"Authorization: Bearer $TOKEN\" x", "curl -H 'Authorization: Bearer ${TOKEN}'",
		"psql postgres://app:$PW@db/x", "https://$TOKEN@example.com", "https://${U}:${PW}@example.com",
		"API_TOKEN=$(gh auth token) x", "API_TOKEN=`gh auth token` x", "API_TOKEN=", "DB_PASS= ./run",
		"git clone git@example.com:o/r.git", "ssh://git@example.com/o/r", "curl https://example.com/a?b=c@d",
		"echo $PWD; PWD=/tmp x", "pass=3 fail=0", "SORT_KEY=name", "MAX_TOKENS=100", "explain the bearer token", "npm_config_registry=x",
		"half_life_of_things", "is the token expired?",
	} {
		if textLooksSecret(s) {
			t.Errorf("false alarm: %q", s)
		}
	}
}

func TestNameLooksSecret(t *testing.T) {
	for _, s := range []string{"the password: ask the lead", "password: see wiki", "Password: rotate it.", "API key: rotate", "Bearer token docs",
		"Authorization: Bearer token docs", "review https://example.com", "rotate DB_PASS"} {
		if nameLooksSecret(s) {
			t.Errorf("refused: %q", s)
		}
	}
	for _, s := range []string{"password=x", "password: hunter2", "DB_PASS=abc", "https://" + "tok123@example.com", "Authorization: Bearer abc123",
		"password: " + strings.Repeat("abcde", 8), "hf_" + strings.Repeat("aB3", 14)} {
		if !nameLooksSecret(s) {
			t.Errorf("passed: %q", s)
		}
	}
}
