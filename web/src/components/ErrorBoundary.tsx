import { Component } from 'react';
import type { ErrorInfo, ReactNode } from 'react';

export interface ErrorBoundaryProps {
  children: ReactNode;
  /** Called after a render error is caught (the app shell remounts the boundary on the next tab). */
  onError?: () => void;
}

/** A stable callback ref: React calls it once when the element mounts (a ref, not a lifecycle). */
function focusOnMount(el: HTMLDivElement | null): void {
  el?.focus();
}

interface ErrorBoundaryState {
  failed: boolean;
}

/**
 * The app's one error boundary, around the routed view under the shell. The
 * only class component allowed: React 19 catches render errors only in a class.
 * The header and tabs sit outside it and stay usable.
 */
export class ErrorBoundary extends Component<ErrorBoundaryProps, ErrorBoundaryState> {
  state: ErrorBoundaryState = { failed: false };

  static getDerivedStateFromError(): ErrorBoundaryState {
    return { failed: true };
  }

  componentDidCatch(error: Error, info: ErrorInfo): void {
    console.error('Render error in view:', error, info.componentStack);
    this.props.onError?.();
  }

  render(): ReactNode {
    if (!this.state.failed) return this.props.children;
    return (
      // Focus moves to the fallback when it mounts, so it never falls to <body>.
      <div className="status error" role="alert" tabIndex={-1} ref={focusOnMount}>
        Something went wrong in this view{' '}
        <button type="button" onClick={() => window.location.reload()}>
          Reload
        </button>
      </div>
    );
  }
}
