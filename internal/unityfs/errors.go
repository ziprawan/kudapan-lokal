package unityfs

import "errors"

var (
	// ErrInvalidSignature indicates the input does not begin with a recognized Unity bundle signature.
	ErrInvalidSignature = errors.New("unityfs: invalid bundle signature")
	// ErrUnsupportedVersion indicates the bundle or SerializedFile format version is not supported.
	ErrUnsupportedVersion = errors.New("unityfs: unsupported format version")
	// ErrUnsupportedCompression indicates an unrecognized or unsupported block compression algorithm.
	ErrUnsupportedCompression = errors.New("unityfs: unsupported compression")
	// ErrUnsupportedEncryption indicates the bundle uses Unity CN ArchiveStorage encryption, which is not supported.
	ErrUnsupportedEncryption = errors.New("unityfs: unsupported archive encryption")
	// ErrSizeLimitExceeded indicates an uncompressed payload or LZMA dictionary exceeds configured limits.
	ErrSizeLimitExceeded = errors.New("unityfs: size limit exceeded")
	// ErrNoTypeTree indicates an object's SerializedType does not contain an embedded TypeTree.
	ErrNoTypeTree = errors.New("unityfs: no typetree available for object")
	// ErrByteSizeMismatch indicates TypeTree decoding consumed a different byte count than the object's ByteSize.
	ErrByteSizeMismatch = errors.New("unityfs: decoded byte count does not match object byte size")
	// ErrResourceNotFound indicates a referenced .resS or .resource file could not be found in the parent bundle.
	ErrResourceNotFound = errors.New("unityfs: resource file not found")
	// ErrNoParentBundle indicates resource or external resolution was attempted on a standalone SerializedFile.
	ErrNoParentBundle = errors.New("unityfs: serialized file has no parent bundle")
)
