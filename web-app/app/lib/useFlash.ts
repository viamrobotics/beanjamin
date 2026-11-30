"use client";

import { useCallback, useEffect, useRef, useState } from "react";

/**
 * State that shows a value for a while, then falls back to `idle`. Each
 * `flash` restarts the countdown, so an earlier flash can never cut a later
 * one short, and the pending reset is dropped on unmount.
 */
export function useFlash<T>(idle: T): [T, (value: T, ms: number) => void] {
  const [value, setValue] = useState(idle);
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(
    () => () => {
      if (timer.current) clearTimeout(timer.current);
    },
    []
  );

  const flash = useCallback(
    (next: T, ms: number) => {
      if (timer.current) clearTimeout(timer.current);
      setValue(next);
      timer.current = setTimeout(() => {
        timer.current = null;
        setValue(idle);
      }, ms);
    },
    [idle]
  );

  return [value, flash];
}
