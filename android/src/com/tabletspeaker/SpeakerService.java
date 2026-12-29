package com.tabletspeaker;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.media.AudioAttributes;
import android.media.AudioFormat;
import android.media.AudioManager;
import android.media.AudioTrack;
import android.net.wifi.WifiManager;
import android.os.Build;
import android.os.IBinder;
import android.os.PowerManager;

public class SpeakerService extends Service {
    static volatile Receiver rx;
    static volatile boolean running;
    static volatile String error;
    static volatile int targetMs = 90;
    static volatile int bufferedMs;
    static volatile long dropouts;

    private Thread player;
    private WifiManager.WifiLock wifiLock;
    private WifiManager.MulticastLock multicastLock;
    private PowerManager.WakeLock wakeLock;

    @Override public IBinder onBind(Intent intent) { return null; }

    @Override public int onStartCommand(Intent intent, int flags, int startId) {
        if (running) return START_STICKY;
        startForeground(1, buildNotification());
        try {
            Receiver r = new Receiver(Build.MODEL);
            r.start();
            rx = r;
            error = null;
        } catch (Exception e) {
            error = "Could not open port " + Receiver.PORT + ": " + e.getMessage();
            stopForeground(true);
            stopSelf();
            return START_NOT_STICKY;
        }
        WifiManager wm = (WifiManager) getApplicationContext().getSystemService(Context.WIFI_SERVICE);
        if (wm != null) {
            wifiLock = wm.createWifiLock(WifiManager.WIFI_MODE_FULL_HIGH_PERF, "tabletspeaker:wifi");
            wifiLock.acquire();
            multicastLock = wm.createMulticastLock("tabletspeaker:discover");
            multicastLock.acquire();
        }
        PowerManager pm = (PowerManager) getSystemService(Context.POWER_SERVICE);
        wakeLock = pm.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "tabletspeaker:play");
        wakeLock.acquire();
        running = true;
        dropouts = 0;
        player = new Thread(this::playLoop, "speaker-play");
        player.start();
        return START_STICKY;
    }

    @Override public void onDestroy() {
        running = false;
        Receiver r = rx;
        rx = null;
        if (r != null) r.stop();
        if (player != null) player.interrupt();
        if (wifiLock != null && wifiLock.isHeld()) wifiLock.release();
        if (multicastLock != null && multicastLock.isHeld()) multicastLock.release();
        if (wakeLock != null && wakeLock.isHeld()) wakeLock.release();
        super.onDestroy();
    }

    private Notification buildNotification() {
        NotificationManager nm = (NotificationManager) getSystemService(Context.NOTIFICATION_SERVICE);
        Notification.Builder b;
        if (Build.VERSION.SDK_INT >= 26) {
            NotificationChannel ch = new NotificationChannel("speaker", "Speaker running",
                    NotificationManager.IMPORTANCE_LOW);
            nm.createNotificationChannel(ch);
            b = new Notification.Builder(this, "speaker");
        } else {
            b = new Notification.Builder(this);
        }
        PendingIntent open = PendingIntent.getActivity(this, 0,
                new Intent(this, MainActivity.class), PendingIntent.FLAG_UPDATE_CURRENT);
        int icon = getResources().getIdentifier("ic_stat", "drawable", getPackageName());
        return b.setSmallIcon(icon != 0 ? icon : android.R.drawable.ic_lock_silent_mode_off)
                .setContentTitle("Tablet Speaker is on")
                .setContentText("Ready to play sound from your PC")
                .setContentIntent(open)
                .setOngoing(true)
                .build();
    }

    private static AudioTrack newTrack(int rate, int channels) {
        int mask = channels == 1 ? AudioFormat.CHANNEL_OUT_MONO : AudioFormat.CHANNEL_OUT_STEREO;
        int frame = 2 * channels;
        int min = AudioTrack.getMinBufferSize(rate, mask, AudioFormat.ENCODING_PCM_16BIT);
        int size = Math.max(min, rate * frame * 60 / 1000);
        AudioTrack.Builder b = new AudioTrack.Builder()
                .setAudioAttributes(new AudioAttributes.Builder()
                        .setUsage(AudioAttributes.USAGE_MEDIA)
                        .setContentType(AudioAttributes.CONTENT_TYPE_MUSIC).build())
                .setAudioFormat(new AudioFormat.Builder()
                        .setEncoding(AudioFormat.ENCODING_PCM_16BIT)
                        .setSampleRate(rate).setChannelMask(mask).build())
                .setTransferMode(AudioTrack.MODE_STREAM)
                .setBufferSizeInBytes(size)
                .setSessionId(AudioManager.AUDIO_SESSION_ID_GENERATE);
        if (Build.VERSION.SDK_INT >= 26) b.setPerformanceMode(AudioTrack.PERFORMANCE_MODE_LOW_LATENCY);
        return b.build();
    }

    private void playLoop() {
        android.os.Process.setThreadPriority(android.os.Process.THREAD_PRIORITY_AUDIO);
        Receiver r = rx;
        AudioTrack track = null;
        int rate = 0, ch = 0, frame = 4, bytesPerMs = 1, trackBytes = 0, lastUnderruns = 0;
        byte[] chunk = new byte[0];
        boolean buffering = true;
        long emptySince = 0;
        try {
            while (running && r != null) {
                int wantRate = r.sampleRate, wantCh = r.channels;
                if (wantRate == 0) { Thread.sleep(50); continue; }
                if (track == null || wantRate != rate || wantCh != ch) {
                    if (track != null) track.release();
                    track = newTrack(wantRate, wantCh);
                    rate = wantRate; ch = wantCh; frame = 2 * ch;
                    bytesPerMs = rate * frame / 1000;
                    trackBytes = track.getBufferSizeInFrames() * frame;
                    chunk = new byte[rate / 100 * frame];
                    buffering = true;
                }
                int target = targetMs * bytesPerMs;
                int avail = r.ring.available();
                if (buffering) {
                    bufferedMs = avail / bytesPerMs;
                    if (avail < target) { r.ring.await(target, 20); continue; }
                    buffering = false;
                    emptySince = 0;
                    track.play();
                    lastUnderruns = track.getUnderrunCount();
                }
                // The PC's clock and ours drift apart; if we fall behind, jump forward.
                int keep = Math.max(0, target - trackBytes);
                if (avail > keep + 60 * bytesPerMs) {
                    r.ring.skip((avail - keep) / frame * frame);
                }
                int n = r.ring.read(chunk, chunk.length);
                long now = System.nanoTime();
                if (n == 0) {
                    if (emptySince == 0) emptySince = now;
                    int u = track.getUnderrunCount();
                    if (u != lastUnderruns || now - emptySince > 400_000_000L) {
                        // Ran dry: stop and refill before playing again.
                        if (now - r.lastAudioNanos < 1_000_000_000L) dropouts++;
                        track.pause();
                        track.flush();
                        buffering = true;
                        continue;
                    }
                    r.ring.await(1, 10);
                    continue;
                }
                emptySince = 0;
                track.write(chunk, 0, n);
                bufferedMs = (r.ring.available() + Math.min(trackBytes, target)) / bytesPerMs;
            }
        } catch (InterruptedException ignored) {
        } catch (Exception e) {
            error = "Audio error: " + e;
        } finally {
            if (track != null) try { track.release(); } catch (Exception ignored) { }
        }
    }
}
