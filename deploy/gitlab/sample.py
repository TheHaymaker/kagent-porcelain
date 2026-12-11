#!/usr/bin/env python3
"""Create a sample Workbench app project with a backlog of issues.

    GITLAB_TOKEN=... python3 deploy/gitlab/sample.py --group thehaymaker-workbench

For trying GitLab integration and work ingestion without a real app. Makes,
if missing:

    <group>/apps/workbench-sample   the python-fastapi-cloudrun scaffold's
                                    files, published as setup.py publishes
                                    templates (one commit on main)

and gives it labels (feature, bug, chore), two milestones and about twenty
issues that together describe building "book-club", a small tracker for a
team's book club, on that scaffold. Idempotent: labels, milestones and
issues are matched by name or title, and only missing ones are created; an
issue that exists is left as it is, open or closed. Run setup.py first: the
groups must exist. The token is read from the environment and never
printed.

With --template the project goes to <group>/templates instead, where
gitlab_list_templates lists it and gitlab_create_project can fork it like
any template (forks do not copy issues).
"""

import argparse
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from setup import GitLab, die, enc, publish  # noqa: E402

LABELS = [
    ("feature", "#1f75cb", "Something the app should do"),
    ("bug", "#dd2b0e", "Something the app does wrong"),
    ("chore", "#6b6b6b", "Upkeep: tests, dependencies, docs, deployment"),
]

PHASE1 = "Phase 1: Books and votes"
PHASE2 = "Phase 2: Meetings and reading progress"
MILESTONES = [
    (PHASE1, "Members suggest books and vote on what the club reads next."),
    (PHASE2, "The club schedules meetings, tracks reading and keeps notes."),
]

# (title, labels, milestone or None, description)
ISSUES = [
    ("Rename the app to book-club", ["chore"], PHASE1,
     "Replace the `workbench-app` placeholder in the files `scaffold.yaml` lists under "
     "`rename.files` (app/main.py, app/templates/base.html, README.md). Leave the package "
     "name in pyproject.toml alone: uv.lock records it.\n\n"
     "- [ ] The page title and header say \"Book club\"\n- [ ] `make test` passes"),
    ("Suggest a book", ["feature"], PHASE1,
     "As a member I can suggest a book with a title, an author and an optional link and "
     "one-line pitch.\n\n"
     "- [ ] The suggestion form is on the home page\n"
     "- [ ] An empty title or author shows an error and nothing is saved\n"
     "- [ ] The suggestion records who suggested it (the signed-in user's email)"),
    ("List suggested books", ["feature"], PHASE1,
     "The home page lists every open suggestion, newest first, with its title, author, "
     "who suggested it and its vote count.\n\n"
     "- [ ] The list updates without a full page reload after a suggestion (HTMX)\n"
     "- [ ] With no suggestions the page says so and points at the form"),
    ("Vote for a book", ["feature"], PHASE1,
     "Each member has one vote per round and can move it to another book.\n\n"
     "- [ ] Voting for a second book moves the vote rather than adding one\n"
     "- [ ] A member can take their vote back\n"
     "- [ ] Vote counts on the list are correct after each change"),
    ("Close a voting round and pick the next book", ["feature"], PHASE1,
     "An organiser closes the round; the book with most votes becomes \"Reading now\" and "
     "the other suggestions stay for the next round with their votes cleared.\n\n"
     "- [ ] A tie is broken by the earliest suggestion\n"
     "- [ ] Closing a round with no votes is refused with a clear message"),
    ("Organisers list", ["feature"], PHASE1,
     "Only organisers may close rounds and schedule meetings. Organisers are a "
     "comma-separated list of emails in the `ORGANISERS` environment variable.\n\n"
     "- [ ] Organiser-only buttons are hidden from everyone else\n"
     "- [ ] Organiser-only requests from anyone else answer 403"),
    ("Keep the club's data across restarts", ["feature"], PHASE1,
     "Switch the store to Firestore (`DEFAULT_STORE = \"firestore\"` in app/store.py), with "
     "collections named `book-club-books` and `book-club-votes`. Tests keep using the memory "
     "store.\n\n- [ ] Suggestions and votes survive a new revision"),
    ("Schedule a meeting", ["feature"], PHASE2,
     "An organiser schedules the next meeting for the book being read: date, time, place "
     "or video link.\n\n"
     "- [ ] A date in the past is refused\n"
     "- [ ] The home page shows the next meeting at the top"),
    ("RSVP to a meeting", ["feature"], PHASE2,
     "Members answer going / maybe / not going; the meeting shows who is coming.\n\n"
     "- [ ] Changing an answer replaces the old one\n"
     "- [ ] The counts match the list of names"),
    ("Track reading progress", ["feature"], PHASE2,
     "Members record how far they are (a percentage or a chapter) in the current book; "
     "the meeting page shows a small progress bar per member.\n\n"
     "- [ ] Progress over 100% is refused\n"
     "- [ ] Members who have not started are shown as 0%"),
    ("Meeting notes", ["feature"], PHASE2,
     "After a meeting anyone can add notes (plain text, markdown not needed). Notes show "
     "under the meeting, oldest first, with author and time.\n\n"
     "- [ ] Empty notes are refused\n- [ ] Long notes wrap and do not break the layout"),
    ("Past books page", ["feature"], PHASE2,
     "A page lists books the club has read, newest first, with the meeting date and a "
     "link to its notes."),
    ("Export the reading history as CSV", ["feature"], None,
     "A link on the past books page downloads title, author, suggested by, meeting date "
     "and attendee count as CSV. Later: not in the first two phases."),
    ("Vote count goes negative after taking a vote back twice", ["bug"], PHASE1,
     "Steps: vote for a book, click \"Take back\" twice quickly (double click).\n\n"
     "Expected: the count goes back to what it was. Actual: it drops by two and can show -1.\n\n"
     "- [ ] Taking back a vote that is already gone does nothing\n"
     "- [ ] A test covers the double request"),
    ("Suggesting the same book twice creates a duplicate", ["bug"], PHASE1,
     "Two members suggested \"The Overstory\" a minute apart and both appear in the list.\n\n"
     "- [ ] A suggestion whose title and author match an open one (ignoring case and spaces) "
     "is refused with a link to the existing one"),
    ("Meeting times show in UTC", ["bug"], PHASE2,
     "Meetings scheduled for 18:00 show as 17:00 or 16:00 depending on the season. Store "
     "times with their time zone and show them in the club's zone (`CLUB_TIMEZONE`, "
     "default Europe/London).\n\n- [ ] A test covers a date either side of the clock change"),
    ("Add tests for voting rules", ["chore"], PHASE1,
     "Unit tests for one vote per member per round, moving a vote, taking it back, and "
     "closing a round with a tie."),
    ("Accessibility pass on forms", ["chore"], PHASE2,
     "Every input has a label, errors are announced (`aria-live`), and the pages work with "
     "the keyboard alone."),
    ("Document how to run the app locally", ["chore"], None,
     "README: `make install`, `make run`, the environment variables (`ORGANISERS`, "
     "`CLUB_TIMEZONE`, `APP_STORE`) and how to sign in as a test user locally."),
    ("Seed data for the test version", ["chore"], None,
     "A `make seed` target (or a flag on start-up in the test version only) that adds five "
     "books, a few votes and one past meeting, so a new test version is not empty."),
]


def ensure_labels(gl, pid):
    code, have = gl.get(f"/projects/{pid}/labels?per_page=100")
    names = {label["name"] for label in have} if code == 200 else set()
    for name, color, desc in LABELS:
        if name in names:
            continue
        code, out = gl.call("POST", f"/projects/{pid}/labels", {"name": name, "color": color, "description": desc})
        if code == 409:  # created meanwhile, or inherited from a group
            continue
        if code not in (200, 201):
            die(f"cannot create label {name}: HTTP {code} {out}")
        print(f"  created label {name}")


def ensure_milestones(gl, pid):
    code, have = gl.get(f"/projects/{pid}/milestones?per_page=100")
    ids = {m["title"]: m["id"] for m in have} if code == 200 else {}
    for title, desc in MILESTONES:
        if title in ids:
            continue
        code, m = gl.call("POST", f"/projects/{pid}/milestones", {"title": title, "description": desc})
        if code not in (200, 201):
            die(f"cannot create milestone {title}: HTTP {code} {m}")
        ids[title] = m["id"]
        print(f"  created milestone {title}")
    return ids


def existing_titles(gl, pid):
    titles, page = set(), 1
    while True:
        code, issues = gl.get(f"/projects/{pid}/issues?state=all&per_page=100&page={page}")
        if code != 200:
            die(f"cannot list issues: HTTP {code} {issues}")
        if not issues:
            return titles
        titles.update(i["title"] for i in issues)
        if len(issues) < 100:
            return titles
        page += 1


def ensure_issues(gl, pid, milestones):
    have = existing_titles(gl, pid)
    created = 0
    for title, labels, milestone, desc in ISSUES:
        if title in have:
            continue
        body = {"title": title, "description": desc, "labels": ",".join(labels)}
        if milestone:
            body["milestone_id"] = milestones[milestone]
        code, out = gl.call("POST", f"/projects/{pid}/issues", body)
        if code not in (200, 201):
            die(f"cannot create issue {title!r}: HTTP {code} {out}")
        created += 1
    print(f"  issues: {created} created, {len(ISSUES) - created} already there")
    return created


def run(gl, group, name, scaffold, template=False, republish=False):
    sub = "templates" if template else "apps"
    code, parent = gl.get(f"/groups/{enc(f'{group}/{sub}')}")
    if code != 200:
        die(f"group {group}/{sub} not found (HTTP {code}); run setup.py (up.sh gitlab-setup) first")
    proj = publish(gl, parent, scaffold, republish, name=name,
                   description=f"Workbench sample app: a team book club tracker on {scaffold}, "
                               "with a backlog of issues; published from kagent-porcelain")
    pid = proj["id"]
    ensure_labels(gl, pid)
    milestones = ensure_milestones(gl, pid)
    ensure_issues(gl, pid, milestones)
    return proj


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--group", required=True, help="top-level group path, e.g. thehaymaker-workbench")
    ap.add_argument("--base-url", default=os.environ.get("GITLAB_BASE_URL", "https://gitlab.com"))
    ap.add_argument("--name", default="workbench-sample", help="project name (default workbench-sample)")
    ap.add_argument("--scaffold", default="python-fastapi-cloudrun")
    ap.add_argument("--template", action="store_true", help="put the project in <group>/templates, as a template")
    ap.add_argument("--republish", action="store_true", help="replace the project's files with the scaffold's")
    args = ap.parse_args()
    token = os.environ.get("GITLAB_TOKEN")
    if not token:
        die("GITLAB_TOKEN is not set")
    print(f"GitLab at {args.base_url}")
    proj = run(GitLab(args.base_url, token), args.group, args.name, args.scaffold, args.template, args.republish)
    print(f"GITLAB_SAMPLE_PROJECT={proj['path_with_namespace']}")


if __name__ == "__main__":
    main()
