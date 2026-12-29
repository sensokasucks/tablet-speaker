package com.tabletspeaker;

import android.app.Activity;
import android.content.Intent;
import android.content.SharedPreferences;
import android.graphics.Color;
import android.media.AudioManager;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.util.TypedValue;
import android.view.Gravity;
import android.view.WindowManager;
import android.widget.Button;
import android.widget.CheckBox;
import android.widget.LinearLayout;
import android.widget.RadioButton;
import android.widget.RadioGroup;
import android.widget.ScrollView;
import android.widget.TextView;

import java.net.Inet4Address;
import java.net.InetAddress;
import java.net.NetworkInterface;
import java.util.Collections;

public class MainActivity extends Activity {
    private static final int[] DELAYS = { 40, 90, 220 };
    private static final String[] DELAY_NAMES = {
            "Low delay (best over USB)", "Normal", "Extra smooth (weak Wi-Fi)" };

    private final Handler handler = new Handler();
    private TextView status, detail, address;
    private Button toggle;
    private SharedPreferences prefs;

    private TextView text(LinearLayout parent, float sp, int color) {
        TextView t = new TextView(this);
        t.setTextSize(TypedValue.COMPLEX_UNIT_SP, sp);
        t.setTextColor(color);
        t.setGravity(Gravity.CENTER_HORIZONTAL);
        t.setPadding(0, dp(6), 0, dp(6));
        parent.addView(t, new LinearLayout.LayoutParams(-1, -2));
        return t;
    }

    private int dp(int v) { return (int) (v * getResources().getDisplayMetrics().density); }

    @Override protected void onCreate(Bundle saved) {
        super.onCreate(saved);
        prefs = getSharedPreferences("settings", MODE_PRIVATE);
        setVolumeControlStream(AudioManager.STREAM_MUSIC);

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setGravity(Gravity.CENTER_HORIZONTAL);
        root.setPadding(dp(32), dp(40), dp(32), dp(32));

        text(root, 30, Color.WHITE).setText("Tablet Speaker");
        status = text(root, 22, 0xFF4FC3F7);
        detail = text(root, 15, 0xFFB0BEC5);
        address = text(root, 15, 0xFFB0BEC5);

        toggle = new Button(this);
        toggle.setTextSize(TypedValue.COMPLEX_UNIT_SP, 18);
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(dp(260), dp(64));
        lp.topMargin = dp(20);
        lp.bottomMargin = dp(24);
        root.addView(toggle, lp);
        toggle.setOnClickListener(v -> {
            if (SpeakerService.running) stopSpeaker(); else startSpeaker();
        });

        RadioGroup group = new RadioGroup(this);
        int chosen = Math.max(0, Math.min(DELAYS.length - 1, prefs.getInt("delay", 1)));
        for (int i = 0; i < DELAYS.length; i++) {
            RadioButton rb = new RadioButton(this);
            rb.setId(100 + i);
            rb.setText(DELAY_NAMES[i]);
            rb.setTextSize(TypedValue.COMPLEX_UNIT_SP, 16);
            rb.setPadding(dp(8), dp(10), 0, dp(10));
            group.addView(rb);
        }
        group.check(100 + chosen);
        SpeakerService.targetMs = DELAYS[chosen];
        group.setOnCheckedChangeListener((g, id) -> {
            int i = id - 100;
            prefs.edit().putInt("delay", i).apply();
            SpeakerService.targetMs = DELAYS[i];
        });
        root.addView(group, new LinearLayout.LayoutParams(-2, -2));

        CheckBox awake = new CheckBox(this);
        awake.setText("Keep screen on while this is open");
        awake.setTextSize(TypedValue.COMPLEX_UNIT_SP, 16);
        awake.setPadding(dp(8), dp(10), 0, dp(10));
        awake.setChecked(prefs.getBoolean("awake", false));
        applyAwake(awake.isChecked());
        awake.setOnCheckedChangeListener((b, on) -> {
            prefs.edit().putBoolean("awake", on).apply();
            applyAwake(on);
        });
        root.addView(awake, new LinearLayout.LayoutParams(-2, -2));

        text(root, 14, 0xFF78909C).setText(
                "\nRun TabletSpeaker.exe on the PC. It finds this tablet by itself: "
                + "over the USB cable if one is plugged in, otherwise over Wi-Fi.\n"
                + "Use the tablet's volume buttons for loudness. "
                + "Sound keeps playing with the screen off.");

        ScrollView scroll = new ScrollView(this);
        scroll.setFillViewport(true);
        scroll.addView(root);
        setContentView(scroll);

        if (saved == null) startSpeaker();
    }

    private void applyAwake(boolean on) {
        if (on) getWindow().addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON);
        else getWindow().clearFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON);
    }

    private void startSpeaker() {
        Intent i = new Intent(this, SpeakerService.class);
        if (Build.VERSION.SDK_INT >= 26) startForegroundService(i); else startService(i);
    }

    private void stopSpeaker() {
        stopService(new Intent(this, SpeakerService.class));
    }

    private final Runnable tick = this::tickOnce;

    private void tickOnce() {
        refresh();
        handler.postDelayed(tick, 400);
    }

    @Override protected void onResume() {
        super.onResume();
        handler.post(tick);
    }

    @Override protected void onPause() {
        handler.removeCallbacks(tick);
        super.onPause();
    }

    private void refresh() {
        Receiver r = SpeakerService.rx;
        boolean on = SpeakerService.running && r != null;
        toggle.setText(on ? "Turn off" : "Turn on");
        address.setText("This tablet's Wi-Fi address: " + ipAddress());
        if (!on) {
            status.setText(SpeakerService.error != null ? SpeakerService.error : "Off");
            detail.setText("");
            return;
        }
        long now = System.nanoTime();
        if (r.lastAudioNanos != 0 && now - r.lastAudioNanos < 1_000_000_000L) {
            status.setText("Playing over " + r.transport);
            String d = "From " + r.source + "  •  " + r.sampleRate / 1000.0 + " kHz  •  about "
                    + SpeakerService.bufferedMs + " ms buffered";
            if (SpeakerService.dropouts > 0) d += "  •  " + SpeakerService.dropouts + " dropouts";
            detail.setText(d);
        } else if (r.lastPacketNanos != 0 && now - r.lastPacketNanos < 3_000_000_000L) {
            status.setText("Connected, PC is quiet");
            detail.setText("Play something on the PC");
        } else {
            status.setText("Waiting for the PC");
            detail.setText("Start TabletSpeaker.exe on the PC");
        }
    }

    private static String ipAddress() {
        try {
            StringBuilder sb = new StringBuilder();
            for (NetworkInterface ni : Collections.list(NetworkInterface.getNetworkInterfaces())) {
                if (!ni.isUp() || ni.isLoopback()) continue;
                for (InetAddress a : Collections.list(ni.getInetAddresses())) {
                    if (a instanceof Inet4Address) {
                        if (sb.length() > 0) sb.append(", ");
                        sb.append(a.getHostAddress());
                    }
                }
            }
            return sb.length() == 0 ? "not connected" : sb.toString();
        } catch (Exception e) {
            return "unknown";
        }
    }
}
