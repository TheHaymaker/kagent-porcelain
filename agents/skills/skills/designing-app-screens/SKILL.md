---
name: designing-app-screens
description: How to design the screens of an internal app for people who are not technical - starting from their task, one main action per screen, the five states every list or table needs, forms, tables, navigation, phones and keyboards, accessibility, wording, and the shared stylesheet. Use before writing any page or component, whenever you add or change a screen, and as a self-check before every preview.
---

# Designing app screens

The requester judges the app by its screens. They will not read the code;
they will open the test version, often on a phone, and either get their job
done or not. A screen that works but looks unfinished, or leaves them
guessing, reads to them as "broken".

## Start from the task

Before any markup, write one sentence: "<who> opens this to <do what>."
("A shift lead opens this to log a supplier issue and see the open ones.")
Design the main screen so that sentence can be done on it, top to bottom,
without instructions. Everything else is secondary and can wait for a
later phase.

- **One primary action per screen.** One filled button (`button
  type="submit"` or `.primary`); everything else is a plain button or a
  link. When two things look equally important, people stop and wonder.
- **Mirror what they use today.** If there is a spreadsheet or a paper form,
  keep its column names, its order and its words. They already know them.
- **Most used first.** The thing they do daily goes at the top; settings and
  rare actions go below or on another screen.

## The five states of every data view

Any list, table or chart is in one of five states, and each needs its own
design. The scaffolds show all of them for the example list; keep that
when you replace it.

| State | What the person needs | In the scaffolds |
| --- | --- | --- |
| Loading | To know it is working, not empty or stuck | `.loading` with words ("Loading orders…"); never show the empty message while loading |
| Empty | What goes here and how to start | `.empty`: "No orders yet." plus the next step |
| Partial | To trust what is shown and know more exists | Say "Showing 50 of 312" and offer the rest; a half-loaded list that looks complete misleads |
| Error | What happened and what to do now | `role="alert"` with a plain sentence and a "Try again" or another way forward; keep what they typed |
| Success | Proof that it worked | The new row appears, the form clears, the status changes in words |

## Forms

- Every field has a visible `<label>` tied to it (`for`/`id`). Placeholders
  vanish when typing and are not labels.
- Ask for as little as possible. Fill in sensible defaults (today's date,
  the signed-in person) and mark optional fields "(optional)" rather than
  starring required ones.
- Use the right control: a date input for dates, a select for a short fixed
  list, a number input for amounts. Fewer typing mistakes, better phone
  keyboards.
- Say what is wrong next to the field, in plain words that say how to fix
  it ("Type a name for the item, then choose Add."), using `.field-error`
  with `aria-invalid` and `aria-describedby`. One message per code in the
  scaffold's `MESSAGES`; a fallback sentence covers anything unknown.
- Never lose what they typed. After a refused submit the form comes back
  filled in; a button elsewhere on the page must not reset it.
- Show that a save is happening (`.busy`, a disabled button) so they do not
  press twice.

## Tables and lists

- Show the three or four columns they decide by; put the rest on a detail
  view. Right-align numbers (`.num`), write dates the way they do.
- On a phone a wide table cannot fit. Wrap it in `.table-wrap` so it scrolls
  sideways on its own instead of the whole page, or use `ul.rows` with the
  main thing first and details beneath (`.meta`) when there are few columns.
- Add sorting, filtering or search only when they asked for it or the list
  will pass about 20 rows. Before that they are clutter; after it, the list
  is unusable without them. Newest first is the usual right default.
- State in words, not only colour or a symbol: a `.badge` that says "Done"
  or "Overdue".

## Navigation

A one-screen app needs none: do not add a menu, a sidebar or a home page
around a single list. With two or more screens, add `nav.app-nav` in the
header with short noun labels ("Orders", "Suppliers"), mark the current
one with `aria-current="page"`, give every screen its own title, and add
the skip link (`.skip-link`) so keyboard users can pass the menu.

## Phones and keyboards

Many requesters open the test version from a chat message on their phone.

- At 390px wide nothing should need sideways scrolling, no text should
  overlap, and every button should be easy to hit with a thumb. The shared
  stylesheet handles this for its own classes (the header wraps, form rows
  stack, controls are 16px text and 44px tall on touch screens); fixed
  widths, side-by-side columns and long unbroken text are what break it.
- Everything works with the keyboard alone: Tab reaches each control in
  reading order, Enter submits, focus is always visible (never remove the
  outline), and after an action focus lands somewhere sensible, not at the
  top of the page.

## Accessibility basics

These are what makes the app usable for everyone, and what the reviewer and
verifier check:

- Real elements: `<button>` for actions, `<a href>` for going somewhere,
  headings in order, `<table>` with `<th>` for data. A clickable `<div>`
  cannot be reached by keyboard.
- Every control has a name: a label for fields; for buttons, words on the
  button. When several buttons say the same thing, add which one with
  `aria-label` that starts with the visible words ("Mark done: Book room").
- Colours only from the stylesheet's variables. They are checked for
  contrast in light and dark; a new grey usually is not.
- Never colour alone for meaning: pair it with a word or an icon with text.
- Messages that appear after an action use `role="alert"` (problems) or
  `role="status"` (progress) so screen readers announce them.

## Words on the screen

Write for someone who has never seen the app (see
`explaining-in-plain-words` for messages to the requester; the same holds
on screen).

- Buttons say what happens: "Add order", "Send for approval", not "Submit"
  or "OK".
- Errors say what to do, never what the code did: no stack traces, status
  codes, JSON, database IDs or field names like `created_by`.
- Use their words ("supplier", "shift"), the same word for the same thing
  everywhere, and sentence case.

## Use the shared stylesheet

Every scaffold ships `workbench-app.css` (Streamlit: the matching `[theme]`
in `.streamlit/config.toml`). It already styles plain HTML and has classes
for the shell, buttons, forms, tables, rows, badges, cards and the states
above; its top comment lists them. Use those, and put the little that is
particular to this app in `app.css` using the same variables. Do not edit
`workbench-app.css`, and do not add a CSS framework, a component library or
web fonts: they are more to maintain, the strict Content-Security-Policy
blocks CDNs and inline styles, and the app stops looking like it belongs
with the others.

## When someone asks how it looks

If the requester asks how the app looks or wants it to look different, the
Designer reviews the test version against this same standard (its
`designing-screens` skill) and suggests changes. Build the ones the
requester agrees to as you would any other change.

## Before every preview

Open the screen (or read the template as the browser would show it) and
check:

1. Can the one-sentence task be done from the main screen, with one obvious
   primary action?
2. Loading, empty, error and success each look deliberate; the empty state
   says how to start; loading never shows as "nothing here".
3. Submit the form empty and with something too long: the message is next
   to the field, in plain words, and nothing typed was lost.
4. At 390px: no sideways scrolling, no overlapping text, buttons reachable.
5. With the keyboard only: every control reachable, focus visible.
6. Every field has a label; every button says what it does; no meaning by
   colour alone.
7. No raw errors, IDs, field names or placeholder text ("workbench-app",
   "Lorem ipsum", "TODO") anywhere a person can see.
8. Only classes and variables from the shared stylesheet, plus `app.css`.
