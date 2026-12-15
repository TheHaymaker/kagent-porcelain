// What people read when something is refused or goes wrong: plain sentences
// that say what to do next. The page never shows an error's own text, a field
// name or a status code. Add a line for every new `code` the API can answer.
export const MESSAGES = {
  title_required: 'Type a name for the item, then choose Add.',
  title_too_long: 'That name is too long. Keep it to 200 characters or fewer.',
  item_missing: 'That item is no longer in the list. The list below is up to date.',
  offline: 'That did not go through. Check your connection and try again.',
  signed_out: 'Your sign-in has run out. Reload the page to sign in again.',
};

export const FALLBACK = 'Something went wrong on our side. Try again in a moment.';

// Codes that are about one field, so their message belongs next to it.
export const FIELD_OF = { title_required: 'title', title_too_long: 'title' };

export function friendlyMessage(error) {
  if (error?.code && MESSAGES[error.code]) return MESSAGES[error.code];
  if (error?.status === 401 || error?.status === 403) return MESSAGES.signed_out;
  return FALLBACK;
}
