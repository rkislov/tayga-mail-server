package ru.tayga.workspace;

import android.graphics.Canvas;
import android.graphics.ColorFilter;
import android.graphics.Paint;
import android.graphics.PixelFormat;
import android.graphics.drawable.Drawable;

final class WorkspaceIcon extends Drawable {
    private final String kind;
    private final int size;
    private final Paint stroke = new Paint(Paint.ANTI_ALIAS_FLAG);

    WorkspaceIcon(String kind, int color, int size) {
        this.kind = kind;
        this.size = size;
        stroke.setColor(color);
        stroke.setStyle(Paint.Style.STROKE);
        stroke.setStrokeWidth(1.7f);
        stroke.setStrokeCap(Paint.Cap.ROUND);
        stroke.setStrokeJoin(Paint.Join.ROUND);
    }

    @Override public void draw(Canvas canvas) {
        canvas.save();
        canvas.translate(getBounds().left, getBounds().top);
        canvas.scale(getBounds().width() / 24f, getBounds().height() / 24f);
        switch (kind) {
            case "menu" -> {
                line(canvas, 4, 6, 20, 6);
                line(canvas, 4, 12, 20, 12);
                line(canvas, 4, 18, 20, 18);
            }
            case "close" -> {
                line(canvas, 6, 6, 18, 18);
                line(canvas, 18, 6, 6, 18);
            }
            case "previous" -> line(canvas, 14, 5, 7, 12, 14, 19);
            case "next" -> line(canvas, 10, 5, 17, 12, 10, 19);
            case "back" -> line(canvas, 13, 5, 6, 12, 13, 19, 6, 12, 21, 12);
            case "refresh" -> {
                canvas.drawArc(4, 4, 20, 20, -45, 300, false, stroke);
                line(canvas, 13, 7, 18, 7, 18, 2);
            }
            case "home" -> line(canvas, 3, 10, 12, 3, 21, 10, 21, 21, 15, 21, 15, 14, 9, 14, 9, 21, 3, 21, 3, 10);
            case "mail" -> {
                canvas.drawRoundRect(2, 5, 22, 19, 2, 2, stroke);
                line(canvas, 3, 7, 12, 14, 21, 7);
            }
            case "calendar" -> {
                canvas.drawRoundRect(3, 5, 21, 21, 2, 2, stroke);
                line(canvas, 3, 10, 21, 10);
                line(canvas, 8, 3, 8, 7);
                line(canvas, 16, 3, 16, 7);
                line(canvas, 8, 15, 11, 15);
            }
            case "apps" -> {
                canvas.drawRoundRect(3, 3, 10, 10, 1.5f, 1.5f, stroke);
                canvas.drawRoundRect(14, 3, 21, 10, 1.5f, 1.5f, stroke);
                canvas.drawRoundRect(3, 14, 10, 21, 1.5f, 1.5f, stroke);
                canvas.drawRoundRect(14, 14, 21, 21, 1.5f, 1.5f, stroke);
            }
            case "lock" -> {
                canvas.drawRoundRect(5, 10, 19, 21, 2, 2, stroke);
                canvas.drawArc(8, 3, 16, 11, 180, 180, false, stroke);
                line(canvas, 8, 7, 8, 10);
                line(canvas, 16, 7, 16, 10);
                line(canvas, 12, 14, 12, 17);
            }
            case "tasks" -> {
                canvas.drawRoundRect(4, 4, 20, 21, 2, 2, stroke);
                line(canvas, 8, 12, 11, 15, 16, 9);
            }
            case "notes" -> {
                line(canvas, 5, 3, 14, 3, 20, 9, 20, 21, 5, 21, 5, 3);
                line(canvas, 14, 3, 14, 9, 20, 9);
                line(canvas, 8, 13, 16, 13);
                line(canvas, 8, 17, 15, 17);
            }
            case "inbox" -> {
                line(canvas, 3, 10, 6, 5, 18, 5, 21, 10, 21, 19, 3, 19, 3, 10);
                line(canvas, 3, 12, 9, 12, 10, 15, 14, 15, 15, 12, 21, 12);
            }
            case "send" -> {
                line(canvas, 3, 10, 21, 3, 15, 21, 11, 13, 3, 10);
                line(canvas, 11, 13, 21, 3);
            }
            case "trash" -> {
                line(canvas, 5, 7, 19, 7);
                line(canvas, 9, 7, 9, 4, 15, 4, 15, 7);
                line(canvas, 7, 7, 8, 21, 16, 21, 17, 7);
                line(canvas, 11, 11, 11, 17);
                line(canvas, 13, 11, 13, 17);
            }
            case "files" -> line(canvas, 3, 19, 3, 5, 9, 5, 12, 8, 21, 8, 21, 19, 3, 19);
            case "chat" -> {
                line(canvas, 3, 4, 21, 4, 21, 16, 10, 16, 4, 21, 4, 16, 3, 16, 3, 4);
                line(canvas, 7, 9, 17, 9);
                line(canvas, 7, 12, 14, 12);
            }
            case "video" -> {
                canvas.drawRoundRect(2, 6, 15, 18, 2, 2, stroke);
                line(canvas, 15, 10, 22, 6, 22, 18, 15, 14);
            }
            case "phone" -> line(canvas, 4, 3, 8, 3, 10, 8, 7, 10, 10, 14, 14, 17, 17, 14, 21, 16,
                    21, 20, 19, 21, 13, 20, 8, 16, 4, 11, 3, 6, 4, 3);
            case "travel" -> {
                canvas.drawRoundRect(4, 8, 20, 21, 2, 2, stroke);
                line(canvas, 8, 8, 8, 4, 16, 4, 16, 8);
                line(canvas, 8, 12, 8, 18);
                line(canvas, 16, 12, 16, 18);
            }
            default -> {
                canvas.drawCircle(12, 8, 3.5f, stroke);
                canvas.drawRoundRect(5, 15, 19, 21, 3, 3, stroke);
                if ("contacts".equals(kind)) line(canvas, 2, 5, 2, 19);
            }
        }
        canvas.restore();
    }

    private void line(Canvas canvas, float... points) {
        var path = new android.graphics.Path();
        path.moveTo(points[0], points[1]);
        for (int i = 2; i < points.length; i += 2) path.lineTo(points[i], points[i + 1]);
        canvas.drawPath(path, stroke);
    }

    @Override public int getIntrinsicWidth() { return size; }
    @Override public int getIntrinsicHeight() { return size; }
    @Override public int getOpacity() { return PixelFormat.TRANSLUCENT; }
    @Override public void setAlpha(int alpha) { stroke.setAlpha(alpha); }
    @Override public void setColorFilter(ColorFilter filter) { stroke.setColorFilter(filter); }
}
