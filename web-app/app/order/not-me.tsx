"use client";

// Shown after a customer taps "Not {name}?" on the welcome card: the wrong
// greeting is already gone, and they choose between teaching the machine their
// face (the profile page) and ordering straight away.
export function NotMe({
  onTeach,
  onJustOrder,
  onBack,
}: {
  onTeach: () => void;
  onJustOrder: () => void;
  onBack: () => void;
}) {
  return (
    <main className="relative h-full bg-white flex flex-col items-center justify-center p-8 font-sans">
      <button
        type="button"
        onClick={onBack}
        aria-label="Go back"
        className="anim-in absolute left-6 top-6 h-11 w-11 rounded-full border border-neutral-200 bg-white text-neutral-900 transition-colors hover:bg-neutral-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-neutral-400"
      >
        <svg
          aria-hidden="true"
          viewBox="0 0 24 24"
          className="mx-auto h-5 w-5"
          fill="none"
          stroke="currentColor"
          strokeWidth="2"
          strokeLinecap="round"
          strokeLinejoin="round"
        >
          <path d="M15 18l-6-6 6-6" />
        </svg>
      </button>

      <h1 className="anim-in-hero text-3xl sm:text-4xl font-semibold text-neutral-900 mb-3 text-center">
        Sorry about that!
      </h1>
      <p
        className="anim-in-hero text-neutral-500 text-lg text-center mb-10"
        style={{ animationDelay: "150ms" }}
      >
        Want to help me learn your face?
      </p>

      <div className="w-full max-w-sm flex flex-col gap-3">
        <button
          type="button"
          onClick={onTeach}
          className="anim-in-hero press w-full px-6 py-4 text-lg font-medium bg-neutral-900 text-white rounded-full transition-colors hover:bg-neutral-800"
          style={{ animationDelay: "300ms" }}
        >
          Teach me
        </button>
        <button
          type="button"
          onClick={onJustOrder}
          className="anim-in-hero press w-full px-6 py-4 text-lg font-medium bg-white text-neutral-900 border-2 border-neutral-900 rounded-full transition-colors hover:bg-neutral-100"
          style={{ animationDelay: "400ms" }}
        >
          Just order
        </button>
      </div>
    </main>
  );
}
