package syncengine

/*
#cgo LDFLAGS: -framework CoreServices
#include <CoreServices/CoreServices.h>
#include <dispatch/dispatch.h>

void fileEvents(uintptr_t handle, size_t n, char **paths, uint32_t *flags); // in Go

typedef struct {
	FSEventStreamRef stream; // NULL if it couldn't start
	dispatch_queue_t queue;
} eventStream;

static void forward(ConstFSEventStreamRef stream, void *handle, size_t n, void *paths,
	const FSEventStreamEventFlags flags[], const FSEventStreamEventId ids[]) {
	fileEvents((uintptr_t)handle, n, (char **)paths, (uint32_t *)flags);
}

static void nothing(void *unused) {}

// It returns once no event is being handled anymore.
static void stopEvents(eventStream s) {
	if (s.stream != NULL) {
		FSEventStreamStop(s.stream);
		FSEventStreamInvalidate(s.stream);
		FSEventStreamRelease(s.stream);
	}
	dispatch_sync_f(s.queue, NULL, nothing);
	dispatch_release(s.queue);
}

static eventStream startEvents(const char *root, uintptr_t handle, double latency) {
	eventStream s = {NULL, dispatch_queue_create("renao.events", DISPATCH_QUEUE_SERIAL)};
	CFStringRef path = CFStringCreateWithFileSystemRepresentation(NULL, root);
	if (path == NULL) {
		stopEvents(s);
		return s;
	}
	CFArrayRef paths = CFArrayCreate(NULL, (const void **)&path, 1, &kCFTypeArrayCallBacks);
	FSEventStreamContext context = {0, (void *)handle, NULL, NULL, NULL};
	s.stream = FSEventStreamCreate(NULL, forward, &context, paths, kFSEventStreamEventIdSinceNow, latency,
		kFSEventStreamCreateFlagFileEvents | kFSEventStreamCreateFlagNoDefer);
	CFRelease(paths);
	CFRelease(path);
	if (s.stream != NULL) {
		FSEventStreamSetDispatchQueue(s.stream, s.queue);
		if (FSEventStreamStart(s.stream)) {
			return s;
		}
	}
	stopEvents(s);
	s.stream = NULL;
	return s;
}
*/
import "C"

import (
	"errors"
	"runtime/cgo"
	"time"
	"unsafe"
)

const (
	mustScanSubDirs  = C.kFSEventStreamEventFlagMustScanSubDirs
	userDropped      = C.kFSEventStreamEventFlagUserDropped
	kernelDropped    = C.kFSEventStreamEventFlagKernelDropped
	itemCreated      = C.kFSEventStreamEventFlagItemCreated
	itemRemoved      = C.kFSEventStreamEventFlagItemRemoved
	itemRenamed      = C.kFSEventStreamEventFlagItemRenamed
	itemModified     = C.kFSEventStreamEventFlagItemModified
	itemInodeMetaMod = C.kFSEventStreamEventFlagItemInodeMetaMod // such as its times
	itemChangeOwner  = C.kFSEventStreamEventFlagItemChangeOwner  // and permissions
	itemXattrMod     = C.kFSEventStreamEventFlagItemXattrMod
	itemIsFile       = C.kFSEventStreamEventFlagItemIsFile
	itemIsDir        = C.kFSEventStreamEventFlagItemIsDir
)

// eventLatency is how long macOS gathers events after the first.
const eventLatency = 100 * time.Millisecond

// eventStream has the events of everything in a folder.
type eventStream struct {
	stream C.eventStream
	handle cgo.Handle
}

type onEvent func(path string, flags uint32)

// newEventStream calls each for every event, one at a time.
func newEventStream(root string, each onEvent) (*eventStream, error) {
	path := C.CString(root)
	defer C.free(unsafe.Pointer(path))
	handle := cgo.NewHandle(each)
	stream := C.startEvents(path, C.uintptr_t(handle), C.double(eventLatency.Seconds()))
	if stream.stream == nil {
		handle.Delete()
		return nil, errors.New("macOS gives no events")
	}
	return &eventStream{stream, handle}, nil
}

func (s *eventStream) close() {
	C.stopEvents(s.stream)
	s.handle.Delete()
}

//export fileEvents
func fileEvents(handle C.uintptr_t, n C.size_t, paths **C.char, flags *C.uint32_t) {
	each := cgo.Handle(handle).Value().(onEvent)
	for i, path := range unsafe.Slice(paths, n) {
		each(C.GoString(path), uint32(unsafe.Slice(flags, n)[i]))
	}
}
