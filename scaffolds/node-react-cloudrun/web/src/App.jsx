import { useEffect, useRef, useState } from 'react';
import { api as defaultApi } from './api.js';
import { FIELD_OF, MESSAGES, friendlyMessage } from './messages.js';

const APP_NAME = 'workbench-app';

// The browser tab says which screen this is.
function useDocumentTitle(screen) {
  useEffect(() => {
    document.title = `${screen} - ${APP_NAME}`;
  }, [screen]);
}

export default function App({ api = defaultApi }) {
  useDocumentTitle('Items');
  const [me, setMe] = useState(null);
  // The list is always in exactly one state: 'loading', 'failed' (with a
  // message and a way to try again) or 'ready' (with items, or none yet).
  const [list, setList] = useState({ status: 'loading', items: [], message: '' });
  const [attempt, setAttempt] = useState(0);
  const [title, setTitle] = useState('');
  const [titleError, setTitleError] = useState('');
  const [actionError, setActionError] = useState('');
  const [saving, setSaving] = useState(false);
  const [toggling, setToggling] = useState(null);
  const titleInput = useRef(null);

  useEffect(() => {
    let current = true;
    Promise.all([api.me(), api.listItems()])
      .then(([user, items]) => {
        if (!current) return;
        setMe(user);
        setList({ status: 'ready', items, message: '' });
      })
      .catch((err) => {
        if (current) setList({ status: 'failed', items: [], message: friendlyMessage(err) });
      });
    return () => {
      current = false;
    };
  }, [api, attempt]);

  function retry() {
    setList({ status: 'loading', items: [], message: '' });
    setAttempt((n) => n + 1);
  }

  // Refused input goes next to its field; anything else above the list.
  function showFailure(err) {
    if (FIELD_OF[err?.code] === 'title') {
      setTitleError(friendlyMessage(err));
      titleInput.current?.focus();
    } else {
      setActionError(friendlyMessage(err));
    }
  }

  async function refresh() {
    setList({ status: 'ready', items: await api.listItems(), message: '' });
  }

  async function onSubmit(event) {
    event.preventDefault();
    setTitleError('');
    setActionError('');
    if (!title.trim()) {
      // Caught here, so nothing is sent and what they typed stays put.
      setTitleError(MESSAGES.title_required);
      titleInput.current?.focus();
      return;
    }
    setSaving(true);
    try {
      await api.addItem(title);
      setTitle('');
      await refresh();
      titleInput.current?.focus();
    } catch (err) {
      showFailure(err);
    } finally {
      setSaving(false);
    }
  }

  async function onToggle(id) {
    setActionError('');
    setToggling(id);
    try {
      await api.toggleItem(id);
      await refresh();
    } catch (err) {
      showFailure(err);
      // The list may have changed under them; show it as it is now.
      await refresh().catch(() => {});
    } finally {
      setToggling(null);
    }
  }

  const busy = saving || toggling !== null;

  return (
    <>
      {/* One screen needs no navigation. With more than one, add
          <a className="skip-link" href="#main">Skip to content</a> first and
          <nav className="app-nav" aria-label="Main"> inside the header. */}
      <header className="app-header">
        <h1 className="app-name">{APP_NAME}</h1>
        {me && <p className="who">Signed in as {me.email}</p>}
      </header>
      <main id="main">
        {list.status === 'loading' && (
          <p className="loading" role="status">
            Loading items…
          </p>
        )}

        {list.status === 'failed' && (
          <div role="alert">
            <p>The list could not be loaded. {list.message}</p>
            <button type="button" onClick={retry}>
              Try again
            </button>
          </div>
        )}

        {list.status === 'ready' && (
          <section aria-label="Items" aria-busy={busy}>
            <form onSubmit={onSubmit} noValidate>
              <div className="field">
                <label htmlFor="title">New item</label>
                <div className="form-row">
                  <input
                    id="title"
                    ref={titleInput}
                    value={title}
                    maxLength={200}
                    autoComplete="off"
                    aria-invalid={titleError ? 'true' : undefined}
                    aria-describedby={titleError ? 'title-error' : undefined}
                    onChange={(e) => setTitle(e.target.value)}
                  />
                  <button type="submit" disabled={saving}>
                    Add
                  </button>
                </div>
                {titleError && (
                  <p id="title-error" className="field-error" role="alert">
                    {titleError}
                  </p>
                )}
              </div>
            </form>

            <div className="section-head">
              <h2>Items</h2>
              <span className="busy" role="status">
                {busy ? 'Saving…' : ''}
              </span>
            </div>

            {actionError && <p role="alert">{actionError}</p>}

            {list.items.length === 0 ? (
              <div className="empty">
                <p>No items yet.</p>
                <p>Type a name above and choose Add to start the list.</p>
              </div>
            ) : (
              <ul className="rows">
                {list.items.map((item) => (
                  <li key={item.id}>
                    <div className="row-main">
                      <span className={item.done ? 'title done' : 'title'}>{item.title}</span>
                      {/* Done is said in words: a line through the text alone is easy to miss. */}
                      {item.done && <span className="badge success">Done</span>}
                      <span className="meta">added by {item.createdBy}</span>
                    </div>
                    {/* The label starts with the words on the button and adds which item. */}
                    <button
                      type="button"
                      aria-label={`${item.done ? 'Reopen' : 'Mark done'}: ${item.title}`}
                      disabled={toggling === item.id}
                      onClick={() => onToggle(item.id)}
                    >
                      {item.done ? 'Reopen' : 'Mark done'}
                    </button>
                  </li>
                ))}
              </ul>
            )}
          </section>
        )}
      </main>
    </>
  );
}
