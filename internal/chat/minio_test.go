package chat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestHTTPSFromLocalFrontend(t *testing.T) {
	r := httptest.NewRequest("POST", "http://chat.local:18086/api/messages", nil)
	r.Header.Set("Origin", "https://chat.local:18086")
	r.Header.Set("X-Forwarded-Proto", "https")
	r.RemoteAddr = "127.0.0.1:34567"
	if !sameOrigin(r) || !requestHTTPS(r) {
		t.Fatal("TLS terminated by the loopback frontend was not recognized")
	}
	r.RemoteAddr = "192.0.2.34:34567"
	if sameOrigin(r) || requestHTTPS(r) {
		t.Fatal("trusted a non-loopback forwarding header")
	}
}

func TestMinIOObjectsIntegration(t *testing.T) {
	if os.Getenv("TEST_MINIO") != "1" {
		t.Skip("set TEST_MINIO=1 and MINIO_* to test against a private bucket")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cfg := MinIOConfig{Endpoint: os.Getenv("MINIO_ENDPOINT"), AccessKey: os.Getenv("MINIO_ACCESS_KEY"), SecretKey: os.Getenv("MINIO_SECRET_KEY"), Bucket: os.Getenv("MINIO_BUCKET"), Secure: os.Getenv("MINIO_SECURE") == "true"}
	objects, err := OpenMinIO(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// More than an S3 multipart segment, with a request that spans two client chunks.
	payload := bytes.Repeat([]byte("123456789"), 1<<20)
	f := fileRecord{FileInfo: FileInfo{ID: randomID(), Mode: "private", Size: int64(len(payload))}}
	defer func() {
		if err := objects.removeFile(ctx, f); err != nil {
			t.Error(err)
		}
	}()
	for f.Offset < f.Size {
		end := min(f.Offset+fileChunkSize, f.Size)
		if err := objects.appendChunk(ctx, f, payload[f.Offset:end]); err != nil {
			t.Fatal(err)
		}
		f.Offset = end
	}
	replay := func() {
		t.Helper()
		digest := sha256.Sum256(payload[fileChunkSize-2 : fileChunkSize+1])
		ok, err := objects.matchesChunk(ctx, f, fileChunkSize-2, 3, digest)
		if err != nil || !ok {
			t.Fatalf("cross-chunk replay = %v, %v", ok, err)
		}
	}
	replay()
	core := minio.Core{Client: objects.client}
	key := fileKey(f.Mode, f.ID)
	oldUpload, err := core.NewMultipartUpload(ctx, objects.bucket, key, minio.PutObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer core.AbortMultipartUpload(ctx, objects.bucket, key, oldUpload)
	for range 2 {
		if err := objects.finalize(ctx, f); err != nil {
			t.Fatal(err)
		}
		replay()
	}
	if _, err := core.ListObjectParts(ctx, objects.bucket, key, oldUpload, 0, 10); minio.ToErrorResponse(err).Code != "NoSuchUpload" {
		t.Fatalf("stale multipart upload survived finalization: %v", err)
	}
	for item := range objects.client.ListObjectsIter(ctx, objects.bucket, minio.ListObjectsOptions{Prefix: partsPrefix(f.ID), Recursive: true}) {
		t.Fatalf("unexpected staged part or error %v", item.Err)
	}
	file, err := objects.openFile(ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(file)
	file.Close()
	if err != nil || !bytes.Equal(data, payload) {
		t.Fatalf("complete download = %d bytes, %v", len(data), err)
	}
	url := objects.client.EndpointURL()
	url.Path = "/" + objects.bucket + "/" + fileKey(f.Mode, f.ID)
	resp, err := http.Get(url.String())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("anonymous MinIO GET returned %d", resp.StatusCode)
	}

	media := randomID() + ".ogg"
	defer objects.finishMedia(ctx, media, false)
	for range 2 {
		if err := objects.ImportMedia(ctx, media, "audio/ogg", strings.NewReader("OggS"), 4); err != nil {
			t.Fatal(err)
		}
	}
	if err := objects.ImportMedia(ctx, media, "audio/ogg", strings.NewReader("oops"), 4); err == nil {
		t.Fatal("accepted a conflicting existing object")
	}

	store, err := OpenStore(filepath.Join(t.TempDir(), "chat.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, published := range []bool{false, true} {
		name := randomID() + ".png"
		defer objects.finishMedia(ctx, name, false)
		if err := objects.putMedia(ctx, name, "image/png", strings.NewReader("demo"), -1); err != nil {
			t.Fatal(err)
		}
		if published {
			_, err = store.SaveMessage(Message{SessionID: "test", ClientID: name, Kind: "photo", Media: name, MIME: "image/png"})
			if err != nil {
				t.Fatal(err)
			}
		}
		// Limit the scan to this test's outstanding marker in a disposable
		// bucket. Existing application buckets are never swept with a future cutoff.
		if os.Getenv("COMM_TCP_TEST_STORAGE") == "1" {
			if err := objects.cleanupPendingMedia(ctx, store, time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			_, err = objects.client.StatObject(ctx, objects.bucket, "public/media/"+name, minio.StatObjectOptions{})
			if (published && err != nil) || (!published && !missingObject(err)) {
				t.Fatalf("pending media recovery, published=%v, stat=%v", published, err)
			}
		}
	}

	pending := fileRecord{FileInfo: FileInfo{ID: randomID(), Mode: "channel", Offset: 4, Size: 5}}
	defer objects.removeFile(ctx, pending)
	for range 2 {
		if err := objects.ImportFile(ctx, pending.ID, pending.Mode, "uploading", strings.NewReader("goodBADTAIL"), 4); err != nil {
			t.Fatal(err)
		}
	}
	if err := objects.appendChunk(ctx, pending, []byte("!")); err != nil {
		t.Fatal(err)
	}
	pending.Offset = 5
	if err := objects.finalize(ctx, pending); err != nil {
		t.Fatal(err)
	}
	pub, err := objects.openFile(ctx, pending)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	buf, err := io.ReadAll(pub)
	if err != nil || string(buf) != "good!" {
		t.Fatalf("resumed legacy file %q %v", buf, err)
	}
}

func TestMinIOUploadsAndExpiryHTTP(t *testing.T) {
	if os.Getenv("COMM_TCP_TEST_STORAGE") != "1" {
		t.Skip("requires disposable MongoDB and MinIO from with-test-storage.py")
	}
	ctx := context.Background()
	store, err := OpenMongoStore(ctx, os.Getenv("MONGO_URI"), "expiry_"+randomID()[:12])
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	db := store.metadata.(*mongoStore)
	defer db.database.Drop(ctx)
	objects, err := OpenMinIO(ctx, MinIOConfig{Endpoint: os.Getenv("MINIO_ENDPOINT"), Bucket: os.Getenv("MINIO_BUCKET"), AccessKey: os.Getenv("MINIO_ACCESS_KEY"), SecretKey: os.Getenv("MINIO_SECRET_KEY")})
	if err != nil {
		t.Fatal(err)
	}
	app := NewObjectServer(store, objects, nil)
	defer app.Close()
	ts := httptest.NewServer(app)
	defer ts.Close()
	t.Run("channel media", func(t *testing.T) {
		cookie := login(t, ts, "媒体上传者")
		var photo bytes.Buffer
		if err := png.Encode(&photo, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
			t.Fatal(err)
		}
		audio := append([]byte{0x1a, 0x45, 0xdf, 0xa3}, []byte("voice fixture")...)
		check := func(resp *http.Response, kind string) []byte {
			t.Helper()
			defer resp.Body.Close()
			var msg Message
			if err := json.NewDecoder(resp.Body).Decode(&msg); err != nil || resp.StatusCode != 200 {
				t.Fatalf("%s upload: status %d, %v", kind, resp.StatusCode, err)
			}
			saved, err := store.MediaMessage(msg.Media)
			if err != nil || saved.Kind != kind || saved.ID != msg.ID || saved.ChannelID != PublicChannel {
				t.Fatalf("%s MongoDB message: %+v, %v", kind, saved, err)
			}
			object, _, err := objects.open(ctx, "public/media/"+saved.Media)
			if err != nil {
				t.Fatal(err)
			}
			defer object.Close()
			data, err := io.ReadAll(object)
			if err != nil {
				t.Fatal(err)
			}
			return data
		}
		data := check(photoUpload(t, ts.URL+"/api/photos", cookie, photo.Bytes(), "photo"), "photo")
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil || img.Bounds() != image.Rect(0, 0, 2, 3) {
			t.Fatalf("MinIO photo did not decode to its uploaded dimensions: %v", err)
		}
		if data := check(uploadAudio(t, ts, cookie, audio, "audio"), "audio"); !bytes.Equal(data, audio) {
			t.Fatal("MinIO recording differs from uploaded bytes")
		}
	})
	owner, visitor := newFileBrowser(t, ts), newFileBrowser(t, ts)
	owner.login("上传者")
	for _, mode := range []string{"channel", "private"} {
		f := owner.create(mode, mode, PublicChannel, 3)
		path := "/api/files/" + f.ID
		owner.chunk(path, 0, "abc", digest("abc"), 200)
		owner.call("POST", path+"/complete", "", nil, 200)
		rec, err := store.fileByID(f.ID)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Name != "资料.bin" || rec.Size != 3 || rec.Mode != mode || rec.Status != "ready" || rec.expires <= time.Now().Unix() {
			t.Fatalf("MongoDB file metadata missing or incorrect for %s", mode)
		}
		object, _, err := objects.open(ctx, fileKey(mode, f.ID))
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(object)
		object.Close()
		if err != nil || string(content) != "abc" {
			t.Fatalf("MinIO content for %s = %q, %v", mode, content, err)
		}
		if _, err := db.entries.UpdateByID(ctx, f.ID, bson.M{"$set": bson.M{"file.expires": time.Now().Add(-time.Second).Unix()}}); err != nil {
			t.Fatal(err)
		}
		owner.call("GET", path+"/content", "", map[string]string{"Range": "bytes=1-"}, 410)
		if mode == "private" {
			visitor.call("GET", "/api/shares/"+rec.token+"/content", "", nil, 410)
		}
		app.cleanupFiles()
		if _, err := objects.client.StatObject(ctx, objects.bucket, fileKey(mode, f.ID), minio.StatObjectOptions{}); !missingObject(err) {
			t.Fatalf("expired %s object remains, stat error %v", mode, err)
		}
	}
	f := owner.create("abandoned", "private", "", 5)
	path := "/api/files/" + f.ID
	owner.chunk(path, 0, "abc", digest("abc"), 200)
	if _, err := db.entries.UpdateByID(ctx, f.ID, bson.M{"$set": bson.M{"file.updated": time.Now().Add(-25 * time.Hour).Unix()}}); err != nil {
		t.Fatal(err)
	}
	owner.chunk(path, 3, "de", digest("de"), 410)
	app.cleanupFiles()
	if _, err := objects.client.StatObject(ctx, objects.bucket, partKey(f.ID, 0), minio.StatObjectOptions{}); !missingObject(err) {
		t.Fatalf("abandoned part remains, stat error %v", err)
	}
}
