// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it } from 'vitest';
import App from '../web/src/App.jsx';
import { ApiError } from '../web/src/api.js';
import { FALLBACK, friendlyMessage } from '../web/src/messages.js';

function fakeApi(overrides = {}) {
  const items = [];
  return {
    me: async () => ({ email: 'alice@example.com' }),
    listItems: async () => items.map((i) => ({ ...i })),
    addItem: async (title) => {
      const item = { id: items.length + 1, title, createdBy: 'alice@example.com', done: false };
      items.push(item);
      return item;
    },
    toggleItem: async (id) => {
      const item = items.find((i) => i.id === id);
      item.done = !item.done;
      return item;
    },
    ...overrides,
  };
}

// A promise the test settles by hand, to look at the screen while it waits.
function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

async function typeAndAdd(title) {
  fireEvent.change(screen.getByLabelText('New item'), { target: { value: title } });
  await act(async () => fireEvent.click(screen.getByRole('button', { name: 'Add' })));
}

afterEach(cleanup);

describe('App', () => {
  it('shows the signed-in user, the empty state with a next step, and names the tab', async () => {
    render(<App api={fakeApi()} />);
    expect(await screen.findByText('Signed in as alice@example.com')).toBeTruthy();
    expect(screen.getByText('No items yet.')).toBeTruthy();
    expect(screen.getByText(/choose Add to start the list/)).toBeTruthy();
    expect(document.title).toBe('Items - workbench-app');
  });

  it('says it is loading, and not that the list is empty, until the list arrives', async () => {
    const list = deferred();
    render(<App api={fakeApi({ listItems: () => list.promise })} />);
    expect(screen.getByRole('status').textContent).toMatch(/Loading items/);
    expect(screen.queryByText('No items yet.')).toBeNull();

    await act(async () => list.resolve([]));
    expect(screen.getByText('No items yet.')).toBeTruthy();
    expect(screen.queryByText(/Loading items/)).toBeNull();
  });

  it('shows a plain message and a working "Try again" when the list cannot load', async () => {
    let calls = 0;
    const listItems = async () => {
      calls += 1;
      if (calls === 1) throw new ApiError('Network request failed', { code: 'offline' });
      return [];
    };
    render(<App api={fakeApi({ listItems })} />);
    const alert = await screen.findByRole('alert');
    expect(alert.textContent).toMatch(/could not be loaded.*Check your connection/);
    expect(alert.textContent).not.toMatch(/Network request failed/);
    expect(screen.queryByText('No items yet.')).toBeNull();

    await act(async () => fireEvent.click(screen.getByRole('button', { name: 'Try again' })));
    expect(await screen.findByText('No items yet.')).toBeTruthy();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('adds an item, then marks it done in words and reopens it', async () => {
    render(<App api={fakeApi()} />);
    await screen.findByText('Signed in as alice@example.com');
    await typeAndAdd('Book room');
    expect(await screen.findByText('Book room')).toBeTruthy();
    expect(screen.getByLabelText('New item').value).toBe('');
    expect(screen.queryByText('Done')).toBeNull();

    // The button is named after its item, and the state is a word, not a glyph.
    await act(async () => fireEvent.click(screen.getByRole('button', { name: 'Mark done: Book room' })));
    expect(await screen.findByRole('button', { name: 'Reopen: Book room' })).toBeTruthy();
    expect(screen.getByText('Done')).toBeTruthy();
  });

  it('asks for a name in plain words, next to the field, without calling the API', async () => {
    let called = false;
    const api = fakeApi({
      addItem: async () => {
        called = true;
      },
    });
    render(<App api={api} />);
    await screen.findByText('Signed in as alice@example.com');
    await typeAndAdd('   ');
    const alert = await screen.findByRole('alert');
    expect(alert.textContent).toBe('Type a name for the item, then choose Add.');
    expect(alert.id).toBe(screen.getByLabelText('New item').getAttribute('aria-describedby'));
    expect(screen.getByLabelText('New item').getAttribute('aria-invalid')).toBe('true');
    expect(called).toBe(false);
  });

  it('turns API refusals into plain sentences and keeps what was typed', async () => {
    const addItem = async () => {
      throw new ApiError('title must be at most 200 characters', { code: 'title_too_long', status: 422 });
    };
    render(<App api={fakeApi({ addItem })} />);
    await screen.findByText('Signed in as alice@example.com');
    await typeAndAdd('Far too long');
    const alert = await screen.findByRole('alert');
    expect(alert.textContent).toMatch(/too long/);
    expect(alert.textContent).not.toMatch(/title must/);
    expect(screen.getByLabelText('New item').value).toBe('Far too long');
  });

  it('says so when marking an item fails, instead of doing nothing', async () => {
    const toggleItem = async () => {
      throw new ApiError('No such item', { code: 'item_missing', status: 404 });
    };
    render(<App api={fakeApi({ toggleItem })} />);
    await screen.findByText('Signed in as alice@example.com');
    await typeAndAdd('Book room');
    await act(async () => fireEvent.click(screen.getByRole('button', { name: 'Mark done: Book room' })));
    expect((await screen.findByRole('alert')).textContent).toMatch(/no longer in the list/);
  });
});

describe('friendlyMessage', () => {
  it('never passes on an error it does not know', () => {
    expect(friendlyMessage(new Error('ECONNRESET at socket.js:12'))).toBe(FALLBACK);
    expect(friendlyMessage(new ApiError('x', { code: 'brand_new_code', status: 422 }))).toBe(FALLBACK);
    expect(friendlyMessage(undefined)).toBe(FALLBACK);
  });

  it('knows a lost sign-in from its status', () => {
    expect(friendlyMessage(new ApiError('Sign-in required', { status: 401 }))).toMatch(/Reload the page/);
  });
});
