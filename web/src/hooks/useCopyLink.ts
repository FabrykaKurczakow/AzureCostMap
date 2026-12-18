import { useRef, useState } from 'react';

/** How long a copy button reads "Copied" / "Copy failed" before it reverts. */
export const COPY_FEEDBACK_MS = 2000;

export interface CopyLink {
  /** Copies `url` to the clipboard. */
  copy: (url: string) => void;
  /** The button's label for a moment after a copy ("Copied" / "Copy failed"); null otherwise. */
  label: string | null;
  /** The last failure ("Copy failed: …"), shown as a note until the next copy succeeds. */
  error: string | null;
}

/**
 * A "Copy link" action with visible feedback: the button label flips for COPY_FEEDBACK_MS, a
 * failure stays as text, and every outcome is also passed to `announce` (the live region). The
 * clipboard API needs a secure context (localhost is one).
 */
export function useCopyLink(announce: (text: string) => void): CopyLink {
  const [state, setState] = useState<{ id: number; label: string | null; error: string | null }>({
    id: 0,
    label: null,
    error: null,
  });
  const next = useRef(0);
  const done = (ok: boolean, text: string): void => {
    announce(text);
    next.current += 1;
    const id = next.current;
    setState({ id, label: ok ? 'Copied' : 'Copy failed', error: ok ? null : text });
    // Event-driven timer (no effect): only the latest copy reverts its own label.
    window.setTimeout(
      () => setState((s) => (s.id === id ? { ...s, label: null } : s)),
      COPY_FEEDBACK_MS,
    );
  };
  const copy = (url: string): void => {
    if (!navigator.clipboard) {
      done(false, 'Copy failed: clipboard not available');
      return;
    }
    navigator.clipboard.writeText(url).then(
      () => done(true, 'Link copied'),
      (e: unknown) => done(false, `Copy failed: ${e instanceof Error ? e.message : String(e)}`),
    );
  };
  return { copy, label: state.label, error: state.error };
}
