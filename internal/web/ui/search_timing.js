// Keep the timer and cancellation with the view that owns the request.
export function searchTiming(maxDelay, burstFloor = 80) {
  let lastEdit = -Infinity;
  let slow = false;

  return {
    delay(text) {
      const now = Date.now();
      const gap = now - lastEdit;
      lastEdit = now;
      if (!text) return 0;
      if (slow) return maxDelay;
      // After a pause, send a pasted query immediately. Give a first character
      // a short wait so a second keystroke can replace it before the read.
      if (gap >= 200) return text.length > 1 ? 0 : 24;
      // During a burst, wait just past the next expected keystroke.
      return Math.min(maxDelay, Math.max(burstFloor, gap + 20));
    },

    // Only the owner of a successful read calls the returned function. If a
    // newer edit cancels the read, keep the longer delay until a fast reply.
    begin() {
      slow = true;
      const start = Date.now();
      return () => { slow = Date.now() - start >= 100; };
    },
  };
}
