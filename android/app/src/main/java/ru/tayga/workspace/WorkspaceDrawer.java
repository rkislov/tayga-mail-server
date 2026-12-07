package ru.tayga.workspace;

import android.content.res.ColorStateList;
import android.graphics.Color;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.graphics.drawable.RippleDrawable;
import android.view.Gravity;
import android.view.View;
import android.widget.Button;
import android.widget.CheckBox;
import java.util.function.Consumer;
import android.widget.FrameLayout;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

final class WorkspaceDrawer {
    private static final int INK = 0xff142e25;
    private static final int MUTED = 0xff465e54;
    private static final int GREEN = 0xff17664f;
    private static final int SELECTED = 0xffd9eee3;
    private final WorkspaceActivity activity;
    private final FrameLayout root;
    private final FrameLayout overlay;
    private final LinearLayout rows;
    private final View underlying;
    private final int underlyingAccessibility;

    WorkspaceDrawer(WorkspaceActivity activity, FrameLayout root, String title, String account, Runnable dismiss) {
        this.activity = activity;
        this.root = root;
        underlying = root.getChildAt(0);
        underlyingAccessibility = underlying.getImportantForAccessibility();
        underlying.setImportantForAccessibility(View.IMPORTANT_FOR_ACCESSIBILITY_NO_HIDE_DESCENDANTS);

        overlay = new FrameLayout(activity);
        var scrim = new View(activity);
        scrim.setBackgroundColor(0x6410231b);
        scrim.setImportantForAccessibility(View.IMPORTANT_FOR_ACCESSIBILITY_NO);
        scrim.setOnClickListener(v -> dismiss.run());
        overlay.addView(scrim, new FrameLayout.LayoutParams(-1, -1));

        var panel = new LinearLayout(activity);
        panel.setOrientation(LinearLayout.VERTICAL);
        panel.setBackgroundColor(0xfffcfefb);
        panel.setAccessibilityPaneTitle(title);
        panel.setClickable(true);
        var header = new LinearLayout(activity);
        header.setGravity(Gravity.CENTER_VERTICAL);
        header.setPadding(dp(20), dp(14), dp(8), dp(4));
        var heading = text(title, 23, INK);
        heading.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        heading.setAccessibilityHeading(true);
        header.addView(heading, new LinearLayout.LayoutParams(0, -2, 1));
        var close = new Button(activity);
        close.setContentDescription("Закрыть меню");
        close.setPadding(dp(12), 0, dp(12), 0);
        close.setStateListAnimator(null);
        close.setBackground(surface(SELECTED));
        close.setCompoundDrawablesWithIntrinsicBounds(new WorkspaceIcon("close", GREEN, dp(22)), null, null, null);
        close.setOnClickListener(v -> dismiss.run());
        header.addView(close, new LinearLayout.LayoutParams(dp(46), dp(46)));
        panel.addView(header);

        var user = text(account, 14, MUTED);
        user.setPadding(dp(20), 0, dp(16), dp(14));
        panel.addView(user, new LinearLayout.LayoutParams(-1, -2));
        var divider = new View(activity);
        divider.setBackgroundColor(0xffd7e3dc);
        panel.addView(divider, new LinearLayout.LayoutParams(-1, dp(1)));

        var scroll = new ScrollView(activity);
        rows = new LinearLayout(activity);
        rows.setOrientation(LinearLayout.VERTICAL);
        rows.setPadding(dp(10), dp(6), dp(10), dp(20));
        scroll.addView(rows, new ScrollView.LayoutParams(-1, -2));
        panel.addView(scroll, new LinearLayout.LayoutParams(-1, 0, 1));
        int available = root.getWidth() - root.getPaddingLeft() - root.getPaddingRight();
        int width = Math.min(dp(360), Math.round(available * .87f));
        overlay.addView(panel, new FrameLayout.LayoutParams(width, -1, Gravity.START));
        root.addView(overlay, new FrameLayout.LayoutParams(-1, -1));
        close.requestFocus();
    }

    void close() {
        root.removeView(overlay);
        underlying.setImportantForAccessibility(underlyingAccessibility);
    }

    void clear() {
        rows.removeAllViews();
    }

    void heading(String title) {
        var heading = text(title, 13, MUTED);
        heading.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        heading.setAccessibilityHeading(true);
        heading.setPadding(dp(10), dp(12), dp(8), dp(5));
        rows.addView(heading);
    }

    void message(String message) {
        var text = text(message, 14, MUTED);
        text.setPadding(dp(10), dp(10), dp(8), dp(10));
        text.setAccessibilityLiveRegion(View.ACCESSIBILITY_LIVE_REGION_POLITE);
        rows.addView(text);
    }

    void entry(String icon, String title, String detail, String trailing, boolean selected, Runnable choose) {
        var row = new LinearLayout(activity);
        row.setGravity(Gravity.CENTER_VERTICAL);
        row.setPadding(dp(10), dp(8), dp(10), dp(8));
        row.setMinimumHeight(dp(48));
        row.setBackground(surface(selected ? SELECTED : Color.TRANSPARENT));
        row.setFocusable(true);
        row.setScreenReaderFocusable(true);
        row.setSelected(selected);
        row.setOnClickListener(view -> choose.run());
        var glyph = new android.widget.ImageView(activity);
        glyph.setImageDrawable(new WorkspaceIcon(icon, GREEN, dp(21)));
        glyph.setImportantForAccessibility(View.IMPORTANT_FOR_ACCESSIBILITY_NO);
        row.addView(glyph, new LinearLayout.LayoutParams(dp(23), dp(23)));

        var labels = new LinearLayout(activity);
        labels.setOrientation(LinearLayout.VERTICAL);
        labels.setPadding(dp(12), 0, dp(6), 0);
        var label = text(title, 16, INK);
        if (selected) label.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        labels.addView(label);
        if (!detail.isEmpty()) labels.addView(text(detail, 13, MUTED));
        row.addView(labels, new LinearLayout.LayoutParams(0, -2, 1));
        if (!trailing.isEmpty()) {
            var count = text(trailing, 13, GREEN);
            count.setContentDescription("Непрочитанные письма: " + trailing);
            count.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
            row.addView(count);
        }
        rows.addView(row, new LinearLayout.LayoutParams(-1, -2));
    }

    void toggle(String title, String detail, int color, boolean checked, Consumer<Boolean> change) {
        var row = new LinearLayout(activity);
        row.setGravity(Gravity.CENTER_VERTICAL);
        row.setPadding(dp(10), dp(6), dp(8), dp(6));
        row.setMinimumHeight(dp(50));
        row.setBackground(surface(Color.TRANSPARENT));
        var dot = new View(activity);
        var fill = new GradientDrawable();
        fill.setCornerRadius(dp(5));
        fill.setColor(color);
        dot.setBackground(fill);
        dot.setImportantForAccessibility(View.IMPORTANT_FOR_ACCESSIBILITY_NO);
        var dotParams = new LinearLayout.LayoutParams(dp(10), dp(10));
        dotParams.setMarginEnd(dp(12));
        row.addView(dot, dotParams);
        var labels = new LinearLayout(activity);
        labels.setOrientation(LinearLayout.VERTICAL);
        labels.setImportantForAccessibility(View.IMPORTANT_FOR_ACCESSIBILITY_NO_HIDE_DESCENDANTS);
        labels.addView(text(title, 16, INK));
        if (!detail.isEmpty()) labels.addView(text(detail, 13, MUTED));
        row.addView(labels, new LinearLayout.LayoutParams(0, -2, 1));
        var check = new CheckBox(activity);
        check.setContentDescription(title);
        check.setButtonTintList(ColorStateList.valueOf(GREEN));
        check.setChecked(checked);
        check.setOnCheckedChangeListener((control, enabled) -> change.accept(enabled));
        row.addView(check, new LinearLayout.LayoutParams(dp(48), dp(48)));
        row.setOnClickListener(view -> check.toggle());
        rows.addView(row, new LinearLayout.LayoutParams(-1, -2));
    }

    private RippleDrawable surface(int color) {
        var fill = new GradientDrawable();
        fill.setCornerRadius(dp(14));
        fill.setColor(color);
        var mask = new GradientDrawable();
        mask.setCornerRadius(dp(14));
        mask.setColor(Color.WHITE);
        return new RippleDrawable(ColorStateList.valueOf(0x2217664f), fill, mask);
    }

    private TextView text(String value, int size, int color) {
        var view = new TextView(activity);
        view.setText(value);
        view.setTextSize(size);
        view.setTextColor(color);
        return view;
    }

    private int dp(int value) {
        return Math.round(value * activity.getResources().getDisplayMetrics().density);
    }
}
