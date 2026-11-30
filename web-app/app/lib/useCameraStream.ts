"use client";

import { useEffect, useRef, useState, type RefObject } from "react";
import { StreamClient } from "@viamrobotics/sdk";
import type { ViamConnection } from "./viamClient";

export interface CameraStreams {
  getStream(name: string): Promise<MediaStream>;
  remove(name: string): Promise<void>;
}

/**
 * Opens `name`'s stream after removing any stale one. Resolves to null, with
 * the stream removed again, when `isStopped` turns true while it was opening.
 */
export async function openStream(
  streams: CameraStreams,
  name: string,
  isStopped: () => boolean
): Promise<MediaStream | null> {
  await streams.remove(name).catch(() => {});
  if (isStopped()) return null;
  const media = await streams.getStream(name);
  if (isStopped()) {
    await streams.remove(name).catch(() => {});
    return null;
  }
  return media;
}

/**
 * Plays camera `name` in `videoRef` while `enabled`, and removes the stream
 * when disabled or unmounted.
 */
export function useCameraStream(
  viamConn: ViamConnection | null,
  name: string | null,
  enabled: boolean,
  videoRef: RefObject<HTMLVideoElement | null>
): { ready: boolean; failed: boolean } {
  const [ready, setReady] = useState(false);
  const [failed, setFailed] = useState(false);
  const opened = useRef<{ streams: CameraStreams; name: string } | null>(null);

  useEffect(() => {
    if (!enabled || !viamConn || !name) return;
    let stopped = false;
    const video = videoRef.current;
    const streams = new StreamClient(viamConn.robotClient);

    (async () => {
      try {
        const media = await openStream(streams, name, () => stopped);
        if (!media) return;
        if (stopped) {
          await streams.remove(name).catch(() => {});
          return;
        }
        opened.current = { streams, name };
        if (video) {
          video.srcObject = media;
          await video.play();
          setReady(true);
        }
      } catch (err) {
        console.error("[camera-stream] stream error:", err);
        if (!stopped) setFailed(true);
      }
    })();

    return () => {
      stopped = true;
      if (opened.current) {
        opened.current.streams.remove(opened.current.name).catch(() => {});
        opened.current = null;
      }
      if (video) video.srcObject = null;
      setReady(false);
    };
  }, [viamConn, name, enabled, videoRef]);

  return { ready, failed };
}
