import { Component, type ErrorInfo, type ReactNode } from "react";
import { ErrorState } from "./States";

/**
 * Catches a page that throws while drawing (bad data from an agent, a bug),
 * so one broken screen does not blank the whole app. It says what happened
 * in plain words and offers a reload; the detail goes to the console.
 */
export class ErrorBoundary extends Component<{ children: ReactNode; /** Changing this clears the failure (the person moved to another page). */ resetKey?: string }, { failed: boolean }> {
  override state = { failed: false };

  static getDerivedStateFromError(): { failed: boolean } {
    return { failed: true };
  }

  override componentDidCatch(error: Error, info: ErrorInfo): void {
    console.error("A page failed to draw", error, info.componentStack);
  }

  override componentDidUpdate(prev: { resetKey?: string }): void {
    if (this.state.failed && prev.resetKey !== this.props.resetKey) this.setState({ failed: false });
  }

  override render(): ReactNode {
    if (!this.state.failed) return this.props.children;
    return (
      <div className="page">
        <ErrorState
          title="This page couldn't be shown"
          message="Something on it didn't load the way we expected. Your work is safe. Reloading usually fixes it."
          onRetry={() => window.location.reload()}
        />
      </div>
    );
  }
}
