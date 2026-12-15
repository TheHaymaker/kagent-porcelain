import { useEffect, useRef, useState } from "react";
import { useNavigate } from "react-router";
import { LogIn } from "lucide-react";
import { Button } from "@/ui/Button";
import { ErrorBanner, Loading } from "@/ui/States";
import { useAuth } from "./AuthContext";
import { config } from "@/config";
import { renderGoogleButton } from "./googleSignIn";

/**
 * What a failed sign-in says. A sign-in library's own message is written for
 * developers, so it is never shown as is.
 */
const SIGN_IN_FAILED = "Sign-in didn't work. Try again, or ask a platform engineer if it keeps happening.";

/** Google's own "Sign in with Google" button (authProvider "google"). */
function GoogleButton({ onError }: { onError: (m: string) => void }) {
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (ref.current)
      renderGoogleButton(ref.current).catch(() => onError(SIGN_IN_FAILED));
  }, [onError]);
  return <div ref={ref} className="signin-google" />;
}

export function SignIn({ returnTo }: { returnTo: string }) {
  const { signIn, error: authError } = useAuth();
  const [busy, setBusy] = useState(false);
  const [localError, setError] = useState<string>();
  const error = localError ?? (authError ? SIGN_IN_FAILED : undefined);
  return (
    <main className="signin">
      <div className="signin-card">
        <div className="brand brand-lg" aria-hidden>
          <span className="brand-mark">W</span>
        </div>
        <h1>Welcome to Workbench</h1>
        <p className="muted">
          Say what you need in plain words, like an app, a report or a
          connector. You check the plan, then Workbench builds it and asks
          before anything goes live.
        </p>
        {error && <ErrorBanner message={error} />}
        {config().authProvider === "google" ? (
          <>
            <GoogleButton onError={setError} />
            <p className="muted small">
              Use your Google account. You stay signed in while this tab is
              open.
            </p>
          </>
        ) : (
          <>
            <Button
              variant="primary"
              size="lg"
              icon={<LogIn size={18} />}
              busy={busy}
              onClick={async () => {
                setBusy(true);
                try {
                  await signIn(returnTo);
                } catch {
                  setError(SIGN_IN_FAILED);
                  setBusy(false);
                }
              }}
            >
              Sign in with your company account
            </Button>
            <p className="muted small">
              You'll be sent to your company's sign-in page and brought straight
              back.
            </p>
          </>
        )}
      </div>
    </main>
  );
}

export function AuthCallback() {
  const { completeSignIn } = useAuth();
  const navigate = useNavigate();
  const [error, setError] = useState<string>();
  const done = useRef(false);
  useEffect(() => {
    if (done.current) return;
    done.current = true;
    completeSignIn()
      .then((to) => navigate(to, { replace: true }))
      .catch(() => setError(SIGN_IN_FAILED));
  }, [completeSignIn, navigate]);
  if (error)
    return (
      <main className="signin">
        <div className="signin-card">
          <h1>Sign-in didn't finish</h1>
          <ErrorBanner message={error} />
          <Button
            variant="primary"
            onClick={() => navigate("/", { replace: true })}
          >
            Start again
          </Button>
        </div>
      </main>
    );
  return <Loading label="Finishing sign-in" />;
}
