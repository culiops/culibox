# Security alerts

GitHub raises an alert when a package that a repository uses has a known security hole. This report lists the open critical and high ones. It only reads: nothing was changed.

- Repositories watched: 4. Read to the end this time: 4.
- Open critical and high alerts: 4.
- Waiting for you: 3 entries. Their buttons are under Findings, below this report.

## Needs you

In a numbered entry, update each package to at least the version shown. CuliBox changes nothing itself. Skip sets an entry aside until there is something new to act on.

### 1. acme/shop-api (go)

On the internet: yes, you said so.

- High: golang.org/x/net. Update to 0.38.0 or newer. Attackers use this hole now. GHSA-aaaa-bbbb-0003

### 2. acme/shop-web, folder web (npm)

On the internet: you have not answered yet, so it is treated as if it is.

- Critical: left-pad. Update to 2.0.0 or newer. GHSA-aaaa-bbbb-0001
- High: lodash. Update to 4.17.21 or newer. GHSA-aaaa-bbbb-0002

1 question is under Is this on the internet?, below.

## Is this on the internet?

Until you answer, a repository is treated as if it is on the internet.

- acme/shop-web. Found: a workflow that deploys (ship.yml); a website address (shop.example.com).

To change an earlier answer, open Set aside under Findings.

## Watched only

- acme/docs-site: not on the internet (your answer). 1 open alert: 1 high.
- acme/old-tool: GitHub lists no open alert.

## Medium and low

6 open alerts are medium or low. They are not listed here.

Lists as of: GitHub 2026-12-20 21:17, CISA 2026-12-20 21:17.

Times are UTC. CISA is the US agency that lists the holes attackers are using.
