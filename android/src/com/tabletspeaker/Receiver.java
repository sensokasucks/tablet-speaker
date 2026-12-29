package com.tabletspeaker;

import java.io.DataInputStream;
import java.io.OutputStream;
import java.net.DatagramPacket;
import java.net.DatagramSocket;
import java.net.InetSocketAddress;
import java.net.ServerSocket;
import java.net.Socket;
import java.nio.charset.StandardCharsets;

/**
 * Network side of the speaker. Listens on one port for both transports:
 *   UDP  - used over Wi-Fi (the PC finds us with a broadcast)
 *   TCP  - used over USB (the PC reaches us through "adb forward")
 *
 * Packet: 'T' 'S' 'P' '1', type, ...
 *   type 0  discover            (PC -> tablet)
 *   type 1  hello + name        (tablet -> PC)
 *   type 2  audio: seq(u32) rate(u32) channels(u8) then 16-bit little-endian PCM
 *   type 3  ping                (PC -> tablet, answered with hello)
 * Over TCP each packet is prefixed with its length (u16, big-endian).
 */
final class Receiver {
    static final int PORT = 48123;
    static final int HEADER = 14;

    final Ring ring = new Ring(2 * 1024 * 1024);
    volatile int sampleRate = 0;
    volatile int channels = 2;
    volatile long lastPacketNanos = 0;
    volatile long lastAudioNanos = 0;
    volatile String source = "";
    volatile String transport = "";
    volatile long lost = 0;

    private final String name;
    private volatile boolean running;
    private DatagramSocket udp;
    private ServerSocket tcp;
    private volatile Socket client;
    private int lastSeq;
    private boolean haveSeq;

    Receiver(String name) { this.name = name; }

    void start() throws Exception {
        running = true;
        udp = new DatagramSocket(null);
        udp.setReuseAddress(true);
        udp.setReceiveBufferSize(256 * 1024);
        udp.bind(new InetSocketAddress(PORT));
        tcp = new ServerSocket();
        tcp.setReuseAddress(true);
        tcp.bind(new InetSocketAddress(PORT));
        new Thread(this::udpLoop, "speaker-udp").start();
        new Thread(this::tcpLoop, "speaker-tcp").start();
    }

    void stop() {
        running = false;
        try { udp.close(); } catch (Exception ignored) { }
        try { tcp.close(); } catch (Exception ignored) { }
        Socket c = client;
        if (c != null) try { c.close(); } catch (Exception ignored) { }
    }

    private byte[] hello() {
        byte[] n = name.getBytes(StandardCharsets.UTF_8);
        byte[] out = new byte[5 + n.length];
        out[0] = 'T'; out[1] = 'S'; out[2] = 'P'; out[3] = '1'; out[4] = 1;
        System.arraycopy(n, 0, out, 5, n.length);
        return out;
    }

    private void udpLoop() {
        byte[] buf = new byte[4096];
        DatagramPacket p = new DatagramPacket(buf, buf.length);
        while (running) {
            try {
                p.setLength(buf.length);
                udp.receive(p);
                // A USB stream in progress wins over stray Wi-Fi audio.
                boolean usbActive = client != null;
                int type = handle(buf, p.getLength(), true, usbActive);
                if (type == 0 || type == 3) {
                    byte[] h = hello();
                    udp.send(new DatagramPacket(h, h.length, p.getSocketAddress()));
                }
                if (type == 2 && !usbActive) {
                    source = p.getAddress().getHostAddress();
                    transport = "Wi-Fi";
                }
            } catch (Exception e) {
                if (!running) return;
            }
        }
    }

    private void tcpLoop() {
        byte[] buf = new byte[65536];
        while (running) {
            try (Socket s = tcp.accept()) {
                s.setTcpNoDelay(true);
                OutputStream out = s.getOutputStream();
                byte[] h = hello();
                out.write(new byte[] { (byte) (h.length >> 8), (byte) h.length });
                out.write(h);
                out.flush();
                DataInputStream in = new DataInputStream(s.getInputStream());
                client = s;
                while (running) {
                    int len = in.readUnsignedShort();
                    in.readFully(buf, 0, len);
                    if (handle(buf, len, false, false) == 2) {
                        source = "USB cable";
                        transport = "USB";
                    }
                }
            } catch (Exception e) {
                if (!running) return;
            } finally {
                client = null;
            }
        }
    }

    /** Returns the packet type, or -1 if it is not one of ours. */
    private synchronized int handle(byte[] b, int len, boolean checkSeq, boolean ignoreAudio) {
        if (len < 5 || b[0] != 'T' || b[1] != 'S' || b[2] != 'P' || b[3] != '1') return -1;
        int type = b[4];
        long now = System.nanoTime();
        if (type == 3) { lastPacketNanos = now; return 3; }
        if (type != 2) return type;
        if (len < HEADER || ignoreAudio) return ignoreAudio ? 2 : -1;
        int seq = ((b[5] & 255) << 24) | ((b[6] & 255) << 16) | ((b[7] & 255) << 8) | (b[8] & 255);
        int rate = ((b[9] & 255) << 24) | ((b[10] & 255) << 16) | ((b[11] & 255) << 8) | (b[12] & 255);
        int ch = b[13] & 255;
        if (rate < 8000 || rate > 192000 || ch < 1 || ch > 2) return -1;
        if (checkSeq) {
            if (haveSeq) {
                int d = seq - lastSeq;
                if (d <= 0 && d > -2000) return 2;      // duplicate or late: drop
                if (d > 1 && d < 2000) lost += d - 1;
            }
            lastSeq = seq;
            haveSeq = true;
        } else {
            haveSeq = false;
        }
        if (rate != sampleRate || ch != channels) {
            ring.clear();
            channels = ch;
            sampleRate = rate;
        }
        int frame = 2 * ch;
        int n = (len - HEADER) / frame * frame;
        if (n > 0) ring.write(b, HEADER, n);
        lastPacketNanos = now;
        lastAudioNanos = now;
        return 2;
    }
}
