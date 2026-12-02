package collaboration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
)

const lfsPartSize int64 = 32 << 20

type lfsPartManifest struct {
	Object lfsObject `json:"object"`
	Hashes []string  `json:"hashes"`
}

func lfsPartKey(key string, index int, hash string) string {
	return key + "/parts/" + strconv.Itoa(index) + "-" + hash
}

func (store *s3Store) useLFSParts(key string) bool {
	return store.supabase && strings.HasPrefix(key, "lfs/")
}

func (store *s3Store) Put(ctx context.Context, key string, metadata BlobMetadata, content io.ReadSeeker) error {
	if !store.useLFSParts(key) || metadata.Size <= store.objectLimit() {
		return store.putObject(ctx, key, metadata, content)
	}

	object := lfsObject{OID: metadata.SHA256, Size: metadata.Size}
	reader, ok := content.(io.ReaderAt)
	if !ok || !object.valid() {
		return errors.New("invalid multipart LFS source")
	}

	manifest := lfsPartManifest{Object: object}
	for offset := int64(0); offset < metadata.Size; offset += lfsPartSize {
		size := min(lfsPartSize, metadata.Size-offset)
		part := io.NewSectionReader(reader, offset, size)
		digest := sha256.New()
		if _, err := io.CopyN(digest, part, size); err != nil {
			return err
		}
		hash := hex.EncodeToString(digest.Sum(nil))
		if _, err := part.Seek(0, io.SeekStart); err != nil {
			return err
		}
		partKey := lfsPartKey(key, len(manifest.Hashes), hash)
		if err := store.putObject(ctx, partKey, BlobMetadata{Size: size, SHA256: hash}, part); err != nil {
			return err
		}
		manifest.Hashes = append(manifest.Hashes, hash)
	}

	raw, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	hash := sha256.Sum256(raw)
	return store.putObject(ctx, key+"/parts.json", BlobMetadata{Size: int64(len(raw)), SHA256: hex.EncodeToString(hash[:])}, bytes.NewReader(raw))
}

func (store *s3Store) readLFSPartManifest(ctx context.Context, key string) (lfsPartManifest, BlobMetadata, error) {
	var manifest lfsPartManifest
	body, meta, err := store.openObject(ctx, key+"/parts.json")
	if err != nil {
		return manifest, BlobMetadata{}, err
	}
	defer body.Close()

	var raw bytes.Buffer
	if meta.Size < 1 || meta.Size > 8<<10 {
		return manifest, BlobMetadata{}, errors.New("invalid LFS part manifest size")
	}
	if err := verifyBlobChecksum(io.TeeReader(body, &raw), meta); err != nil {
		return manifest, BlobMetadata{}, err
	}
	if err := json.Unmarshal(raw.Bytes(), &manifest); err != nil {
		return manifest, BlobMetadata{}, err
	}
	object := manifest.Object
	count := (object.Size + lfsPartSize - 1) / lfsPartSize
	if !object.valid() || object.Size <= store.objectLimit() || !strings.HasSuffix(key, "/"+object.OID) ||
		int64(len(manifest.Hashes)) != count {
		return manifest, BlobMetadata{}, errors.New("invalid LFS part manifest")
	}
	for _, hash := range manifest.Hashes {
		if !lfsOID.MatchString(hash) {
			return manifest, BlobMetadata{}, errors.New("invalid LFS part hash")
		}
	}
	return manifest, BlobMetadata{Size: object.Size, SHA256: object.OID}, nil
}

func (store *s3Store) Head(ctx context.Context, key string) (BlobMetadata, error) {
	meta, err := store.headObject(ctx, key)
	if !errors.Is(err, errBlobMissing) || !store.useLFSParts(key) {
		return meta, err
	}

	_, meta, err = store.readLFSPartManifest(ctx, key)
	return meta, err
}

func (store *s3Store) Open(ctx context.Context, key string) (io.ReadCloser, BlobMetadata, error) {
	body, meta, err := store.openObject(ctx, key)
	if !errors.Is(err, errBlobMissing) || !store.useLFSParts(key) {
		return body, meta, err
	}

	manifest, meta, err := store.readLFSPartManifest(ctx, key)
	if err != nil {
		return nil, BlobMetadata{}, err
	}

	reader, writer := io.Pipe()
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		defer cancel()
		defer writer.Close()
		for index, hash := range manifest.Hashes {
			size := min(lfsPartSize, meta.Size-int64(index)*lfsPartSize)
			if err := store.copyLFSPart(ctx, writer, lfsPartKey(key, index, hash), BlobMetadata{Size: size, SHA256: hash}); err != nil {
				_ = writer.CloseWithError(err)
				return
			}
		}
	}()
	return &lfsPartsReader{PipeReader: reader, cancel: cancel}, meta, nil
}

func (store *s3Store) copyLFSPart(ctx context.Context, output io.Writer, key string, expected BlobMetadata) error {
	body, meta, err := store.openObject(ctx, key)
	if err != nil {
		return err
	}
	defer body.Close()
	if meta != expected {
		return errors.New("invalid LFS part metadata")
	}
	return verifyBlobChecksum(io.TeeReader(body, output), expected)
}

type lfsPartsReader struct {
	*io.PipeReader
	cancel context.CancelFunc
}

func (reader *lfsPartsReader) Close() error {
	reader.cancel()
	return reader.PipeReader.Close()
}
