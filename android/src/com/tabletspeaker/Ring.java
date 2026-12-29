package com.tabletspeaker;

/** Thread-safe byte FIFO. When full, the oldest audio is discarded. */
final class Ring {
    private final byte[] buf;
    private int head, size;

    Ring(int capacity) { buf = new byte[capacity]; }

    synchronized int available() { return size; }

    synchronized void clear() { head = 0; size = 0; }

    synchronized void write(byte[] src, int off, int len) {
        if (len > buf.length) { off += len - buf.length; len = buf.length; }
        int over = size + len - buf.length;
        if (over > 0) { head = (head + over) % buf.length; size -= over; }
        int tail = (head + size) % buf.length;
        int first = Math.min(len, buf.length - tail);
        System.arraycopy(src, off, buf, tail, first);
        if (first < len) System.arraycopy(src, off + first, buf, 0, len - first);
        size += len;
        notifyAll();
    }

    synchronized int read(byte[] dst, int len) {
        int n = Math.min(len, size);
        int first = Math.min(n, buf.length - head);
        System.arraycopy(buf, head, dst, 0, first);
        if (first < n) System.arraycopy(buf, 0, dst, first, n - first);
        head = (head + n) % buf.length;
        size -= n;
        return n;
    }

    synchronized void skip(int len) {
        int n = Math.min(len, size);
        head = (head + n) % buf.length;
        size -= n;
    }

    /** Wait until at least `want` bytes are buffered or the timeout passes. */
    synchronized void await(int want, long millis) {
        if (size >= want) return;
        try { wait(millis); } catch (InterruptedException ignored) { }
    }
}
