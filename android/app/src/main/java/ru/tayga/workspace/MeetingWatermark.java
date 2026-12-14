package ru.tayga.workspace;

import android.content.Context;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.graphics.Canvas;
import android.graphics.Paint;
import android.graphics.RectF;
import android.util.Base64;
import android.view.View;

final class MeetingWatermark extends View {
    private final Bitmap logo;
    private final Paint paint = new Paint(Paint.ANTI_ALIAS_FLAG | Paint.FILTER_BITMAP_FLAG);
    private final RectF bounds = new RectF();

    MeetingWatermark(Context context, Bitmap logo) {
        super(context);
        this.logo = logo;
        paint.setAlpha(51);
        setImportantForAccessibility(IMPORTANT_FOR_ACCESSIBILITY_NO);
    }

    static Bitmap decode(String value) {
        int comma = value.indexOf(',');
        if (comma < 0 || !value.startsWith("data:image/")) return null;
        try {
            byte[] image = Base64.decode(value.substring(comma + 1), Base64.DEFAULT);
            var options = new BitmapFactory.Options();
            options.inJustDecodeBounds = true;
            BitmapFactory.decodeByteArray(image, 0, image.length, options);
            if (options.outWidth <= 0 || options.outHeight <= 0) return null;
            options.inJustDecodeBounds = false;
            options.inSampleSize = 1;
            while (Math.max(options.outWidth, options.outHeight) / options.inSampleSize > 480) {
                options.inSampleSize *= 2;
            }
            return BitmapFactory.decodeByteArray(image, 0, image.length, options);
        } catch (IllegalArgumentException error) {
            return null;
        }
    }

    @Override protected void onDraw(Canvas canvas) {
        float density = getResources().getDisplayMetrics().density;
        float step = Math.min(250 * density, Math.max(150 * density, getWidth() / 2.5f));
        float row = step * .625f;
        float scale = Math.min(step * .60f / logo.getWidth(), row * .37f / logo.getHeight());
        float halfWidth = logo.getWidth() * scale / 2, halfHeight = logo.getHeight() * scale / 2;
        bounds.set(-halfWidth, -halfHeight, halfWidth, halfHeight);
        for (float y = row / 2; y < getHeight() + row / 2; y += row) {
            for (float x = step / 2; x < getWidth() + step / 2; x += step) {
                canvas.save();
                canvas.translate(x, y);
                canvas.rotate(-18);
                canvas.drawBitmap(logo, null, bounds, paint);
                canvas.restore();
            }
        }
    }
}
