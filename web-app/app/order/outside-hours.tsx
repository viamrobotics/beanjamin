"use client";

export function OutsideHours({
  loading,
  connected,
  onConfirm,
  onBack,
}: {
  loading: boolean;
  connected: boolean;
  onConfirm: () => void;
  onBack: () => void;
}) {
  return (
    <main className="relative h-full bg-white flex flex-col items-center justify-center p-8 font-sans">
      <h1 className="anim-in-hero text-3xl sm:text-4xl font-semibold text-neutral-900 mb-3 text-center max-w-xl">
        I may not be able to make this right now
      </h1>
      <p
        className="anim-in-hero text-neutral-500 text-lg text-center mb-10 max-w-md"
        style={{ animationDelay: "150ms" }}
      >
        It&apos;s outside my usual hours. Please check that the coffee machine
        is on and warm.
      </p>

      {!connected && (
        <p className="text-neutral-500 text-sm text-center mb-4">
          Waiting to reconnect to the machine…
        </p>
      )}

      <div className="w-full max-w-sm flex flex-col gap-3">
        <button
          type="button"
          onClick={onConfirm}
          disabled={loading || !connected}
          className="anim-in-hero press w-full px-6 py-4 text-lg font-medium bg-neutral-900 text-white rounded-full transition-colors hover:bg-neutral-800 disabled:opacity-30"
          style={{ animationDelay: "300ms" }}
        >
          {loading ? "Placing order..." : "It's on and warm, place my order"}
        </button>
        <button
          type="button"
          onClick={onBack}
          disabled={loading}
          className="anim-in-hero press w-full px-6 py-4 text-lg font-medium bg-white text-neutral-900 border-2 border-neutral-900 rounded-full transition-colors hover:bg-neutral-100 disabled:opacity-30"
          style={{ animationDelay: "400ms" }}
        >
          Go back
        </button>
      </div>
    </main>
  );
}
