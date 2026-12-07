package ru.tayga.workspace;

import android.content.Context;
import android.security.keystore.KeyGenParameterSpec;
import android.security.keystore.KeyProperties;
import android.util.AtomicFile;
import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.security.GeneralSecurityException;
import java.security.KeyStore;
import javax.crypto.Cipher;
import javax.crypto.KeyGenerator;
import javax.crypto.SecretKey;
import javax.crypto.spec.GCMParameterSpec;
import org.json.JSONException;
import org.json.JSONObject;

final class EnrollmentVault {
    record Enrollment(String origin, String credential) {}
    private final String alias;
    private final boolean requireConfirmation;
    private static final int NONCE_BYTES = 12;
    private final byte[] aad;
    private final AtomicFile file;

    EnrollmentVault(Context context) {
        this(context, "enrollment", true);
    }

    EnrollmentVault(Context context, String name, boolean requireConfirmation) {
        this.requireConfirmation = requireConfirmation;
        alias = "tayga-workspace-" + name;
        aad = ("Tayga Workspace " + name + " v1").getBytes(StandardCharsets.UTF_8);
        file = new AtomicFile(new File(context.getNoBackupFilesDir(), name + ".gcm"));
    }

    Enrollment read() throws IOException, GeneralSecurityException, JSONException {
        JSONObject data = readRecord();
        return data == null ? null : new Enrollment(data.getString("origin"), data.getString("credential"));
    }

    JSONObject readRecord() throws IOException, GeneralSecurityException, JSONException {
        if (!file.getBaseFile().exists() && !new File(file.getBaseFile() + ".bak").exists()) {
            return null;
        }
        byte[] bytes = file.readFully();
        if (bytes.length < NONCE_BYTES + 16 || bytes.length > 4096) {
            throw new IOException("Invalid vault");
        }
        Cipher cipher = Cipher.getInstance("AES/GCM/NoPadding");
        cipher.init(Cipher.DECRYPT_MODE, key(false), new GCMParameterSpec(128, bytes, 0, NONCE_BYTES));
        cipher.updateAAD(aad);
        return new JSONObject(new String(cipher.doFinal(bytes, NONCE_BYTES,
                bytes.length - NONCE_BYTES), StandardCharsets.UTF_8));
    }

    void write(Enrollment enrollment) throws IOException, GeneralSecurityException, JSONException {
        writeRecord(new JSONObject().put("origin", enrollment.origin())
                .put("credential", enrollment.credential()));
    }

    void deleteRecord() {
        file.delete();
    }

    void writeRecord(JSONObject record) throws IOException, GeneralSecurityException {
        byte[] data = record.toString().getBytes(StandardCharsets.UTF_8);
        Cipher cipher = Cipher.getInstance("AES/GCM/NoPadding");
        cipher.init(Cipher.ENCRYPT_MODE, key(true));
        cipher.updateAAD(aad);
        byte[] encrypted = cipher.doFinal(data);
        FileOutputStream stream = file.startWrite();
        try {
            stream.write(cipher.getIV());
            stream.write(encrypted);
            file.finishWrite(stream);
        } catch (IOException e) {
            file.failWrite(stream);
            throw e;
        }
    }

    private SecretKey key(boolean create) throws IOException, GeneralSecurityException {
        var store = KeyStore.getInstance("AndroidKeyStore");
        store.load(null);
        var existing = (SecretKey) store.getKey(alias, null);
        if (existing != null || !create) {
            return existing;
        }
        var generator = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore");
        var specification = new KeyGenParameterSpec.Builder(alias,
                KeyProperties.PURPOSE_ENCRYPT | KeyProperties.PURPOSE_DECRYPT)
                .setKeySize(256)
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE);
        if (requireConfirmation) {
            specification.setUserAuthenticationRequired(true)
                    .setUserAuthenticationParameters(60, KeyProperties.AUTH_DEVICE_CREDENTIAL);
        }
        generator.init(specification.build());
        return generator.generateKey();
    }
}
