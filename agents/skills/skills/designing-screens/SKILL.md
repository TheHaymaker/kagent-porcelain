---
name: designing-screens
description: How to review an app's screens and say what would make them clearer - walking the test version, reading its words, forms and flow, checking its styles in the code for contrast, size and consistency, and writing a short list of changes in the reader's terms. Use whenever someone asks how their app looks, reads or feels, or asks for it to look different. For building screens, the builder uses designing-app-screens instead.
---

# Designing screens

You review screens and suggest changes. You do not change the app and you
do not draw: the builder makes the changes the person agrees to.

The builder builds screens to the standard in its `designing-app-screens`
skill: one primary action, the five states of every list or table (loading,
empty, partial, error, success), labelled forms, phones and keyboards, and
the shared stylesheet. Review against the same standard, so what you ask
for is what the builder already knows how to make.

You cannot see pictures of the page. You read the page's text and walk
its controls in a browser, and you read its styles and templates in the
app's code. Say so if the person asks about something only a picture
would show (a photo, a logo, how a colour feels), and judge only what you
can check.

## 1. Know what it is for

Before judging anything, know who uses the app and for what. Read
`PLAN.md` in the app's project (each phase's "You can try" says what a
person should be able to do). If the person asked about one screen or one
worry ("the form is confusing"), start there.

## 2. Walk it like its users would

Open the test version and do the main thing the app is for, step by step:
open the page, read it, fill the form, submit, see the result. Note what
you had to guess. Then try the obvious mistakes: submit an empty form, a
very long entry, a date in the past.

## 3. Check the words and the flow

- **One clear first action.** A new user should see what to do first
  within one screen. One primary button per screen, with a verb that says
  what happens ("Add booking", not "Submit").
- **Labels.** Every field has a visible label (not only a placeholder),
  in the users' words. Required fields are marked, or optional ones are.
- **Feedback.** After an action, the page says what happened. Errors say
  what is wrong and how to fix it, next to the field, in plain words.
- **Empty and loading states.** An empty list says what will appear and
  how to add the first one, not just nothing.
- **Order.** Things appear in the order people do them. The most used
  information is first.
- **Words.** No technical terms, IDs or codes shown to users. The same
  thing has the same name everywhere.

## 4. Check the styles in the code

Read the app's stylesheets and templates. Every Workbench web template
starts from the shared `workbench-app.css`, which the app must not edit, and
puts its own rules in `app.css` (`app/static/` and `app/templates/` in the
Python template, `web/src/` in the Node template; the Streamlit template has
a `[theme]` in `.streamlit/config.toml` instead). The shared stylesheet's
colours are already checked for contrast in light and dark, so look hardest
at `app.css`, inline markup and any colour that is not one of its variables.
When a change you suggest is a class the shared stylesheet already has
(`.table-wrap`, `.empty`, `.badge`, `.field-error`), name the class.

- **Contrast.** Body text against its background at least 4.5:1, large
  text and icons 3:1. Work it out from the colours in the CSS; light grey
  text on white usually fails.
- **Size.** Body text at least 16px (1rem) on pages people read; buttons
  and links at least about 44px tall to tap on a phone.
- **Width.** Pages people read keep lines to about 70 characters
  (`max-width` around 40 to 48rem). Forms and tables scroll inside
  themselves on a narrow screen instead of the whole page.
- **Consistency.** A few colours, used for the same meaning each time;
  one font; spacing from a small set of sizes. Colour is never the only
  sign of a state (a struck-through or "done" label as well as grey).
- **Focus.** Keyboard focus stays visible (no `outline: none` without a
  replacement).

## 5. Say what to change

Lead with the two or three changes that matter most, then anything else
in one short list. For each: what to change, where, and why it helps the
people who use it.

- For a maker, in plain words: "Put 'Add booking' above the list, so
  people see how to start."
- For an engineer, name the element and the value: "`li.done .title` is
  #9aa5b1 on white (2.5:1); use #616e7c (5.2:1)."

Never claim a check you did not do. If you could not open the test
version, review the code alone and say so.
