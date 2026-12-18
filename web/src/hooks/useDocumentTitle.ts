import { useEffect } from 'react';

/**
 * Sets `document.title` while `active` (the tab is shown) and restores the previous title on
 * leaving. An effect: `document.title` is outside React.
 */
export function useDocumentTitle(title: string, active: boolean): void {
  useEffect(() => {
    if (!active) return;
    const previous = document.title;
    document.title = title;
    return () => {
      document.title = previous;
    };
  }, [active, title]);
}
