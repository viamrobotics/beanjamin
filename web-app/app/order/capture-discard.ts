export interface CaptureDiscarder<Conn> {
  /** Marks the captures as kept: later discards do nothing. */
  commit(): void;
  /** Drops the captures for email on conn, unless they were committed or there is no connection. */
  discard(conn: Conn | null, email: string): void;
}

/**
 * Tracks whether a face registration was confirmed, so that leaving the
 * screen any other way discards the captured photos through cancel.
 */
export function makeCaptureDiscarder<Conn>(
  cancel: (conn: Conn, email: string) => Promise<unknown>,
  onError: (err: unknown) => void,
): CaptureDiscarder<Conn> {
  let committed = false;
  return {
    commit() {
      committed = true;
    },
    discard(conn, email) {
      if (committed || !conn) return;
      cancel(conn, email).catch(onError);
    },
  };
}
