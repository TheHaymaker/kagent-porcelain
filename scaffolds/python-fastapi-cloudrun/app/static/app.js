// Tells the person when a request failed in a way the page could not show by
// itself: the connection dropped, their sign-in ran out, or the app crashed.
// Without this, HTMX leaves the page unchanged and the click looks ignored.
// Refused input is different: the server answers with the page fragment and
// a plain message in it (see MESSAGES in app/main.py).
//
// A file, not an inline script: the Content-Security-Policy allows only
// scripts and styles served from this app.
(function () {
  var MESSAGES = {
    offline: 'That did not go through. Check your connection and try again.',
    signedOut: 'Your sign-in has run out. Reload the page to sign in again.',
    failed: 'Something went wrong and that was not saved. Try again in a moment.',
  };

  function show(text) {
    var box = document.getElementById('page-error');
    if (!box) return;
    box.textContent = text;
    box.hidden = false;
  }

  document.addEventListener('htmx:beforeRequest', function () {
    var box = document.getElementById('page-error');
    if (box) box.hidden = true;
  });
  document.addEventListener('htmx:responseError', function (event) {
    var status = event.detail.xhr ? event.detail.xhr.status : 0;
    show(status === 401 || status === 403 ? MESSAGES.signedOut : MESSAGES.failed);
  });
  document.addEventListener('htmx:sendError', function () {
    show(MESSAGES.offline);
  });
  document.addEventListener('htmx:timeout', function () {
    show(MESSAGES.offline);
  });
})();
