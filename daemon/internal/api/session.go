package api

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"daemon/internal/api/daemonv1"
	"daemon/internal/session"
)

// Session is what the API needs to sign this computer in and out, and to change
// who is signed in.
type Session interface {
	StartSignIn(provider string) (page string, err error)
	SignOut(ctx context.Context) (endedOnServer bool, err error)
	Watch(ctx context.Context) <-chan session.Status
	SetName(ctx context.Context, name string) error
	SetPicture(ctx context.Context, picture []byte) error
	Picture(ctx context.Context) ([]byte, error)
}

type sessionService struct {
	daemonv1.UnimplementedSessionServiceServer
	session Session
}

func (s *sessionService) StartSignIn(_ context.Context, req *daemonv1.StartSignInRequest) (*daemonv1.StartSignInResponse, error) {
	var provider string
	switch req.GetProvider() {
	case daemonv1.Provider_PROVIDER_GITHUB:
		provider = "github"
	case daemonv1.Provider_PROVIDER_GOOGLE:
		provider = "google"
	default:
		return nil, status.Errorf(codes.InvalidArgument, "unknown provider %v", req.GetProvider())
	}
	page, err := s.session.StartSignIn(provider)
	if err != nil {
		return nil, err
	}
	return &daemonv1.StartSignInResponse{Url: page}, nil
}

func (s *sessionService) SignOut(ctx context.Context, _ *daemonv1.SignOutRequest) (*daemonv1.SignOutResponse, error) {
	ended, err := s.session.SignOut(ctx)
	if err != nil {
		return nil, err
	}
	return &daemonv1.SignOutResponse{EndedOnServer: ended}, nil
}

func (s *sessionService) WatchSession(_ *daemonv1.WatchSessionRequest, stream grpc.ServerStreamingServer[daemonv1.WatchSessionResponse]) error {
	for current := range s.session.Watch(stream.Context()) {
		if err := stream.Send(&daemonv1.WatchSessionResponse{Session: sessionToProto(current)}); err != nil {
			return err
		}
	}
	return nil
}

func (s *sessionService) SetName(ctx context.Context, req *daemonv1.SetNameRequest) (*daemonv1.SetNameResponse, error) {
	if err := s.session.SetName(ctx, req.GetName()); err != nil {
		return nil, err
	}
	return &daemonv1.SetNameResponse{}, nil
}

func (s *sessionService) SetPicture(ctx context.Context, req *daemonv1.SetPictureRequest) (*daemonv1.SetPictureResponse, error) {
	if err := s.session.SetPicture(ctx, req.GetImage()); err != nil {
		return nil, err
	}
	return &daemonv1.SetPictureResponse{}, nil
}

func (s *sessionService) GetPicture(ctx context.Context, _ *daemonv1.GetPictureRequest) (*daemonv1.GetPictureResponse, error) {
	picture, err := s.session.Picture(ctx)
	if err != nil {
		return nil, err
	}
	return &daemonv1.GetPictureResponse{Image: picture}, nil
}

func sessionToProto(s session.Status) *daemonv1.Session {
	out := &daemonv1.Session{Failure: failureToProto(s.Failure)}
	switch s.State {
	case session.SignedOut:
		out.State = &daemonv1.Session_SignedOut{SignedOut: &daemonv1.SignedOut{}}
	case session.SigningIn:
		out.State = &daemonv1.Session_SigningIn{SigningIn: &daemonv1.SigningIn{}}
	case session.SignedIn:
		out.State = &daemonv1.Session_SignedIn{SignedIn: &daemonv1.SignedIn{User: userToProto(s.User)}}
	default:
		out.State = &daemonv1.Session_Unavailable{Unavailable: &daemonv1.Unavailable{User: userToProto(s.User)}}
	}
	return out
}

// userToProto returns nil if the user isn't known.
func userToProto(u session.User) *daemonv1.User {
	if u == (session.User{}) {
		return nil
	}
	return &daemonv1.User{Id: u.ID, Name: u.Name, Email: u.Email, Picture: u.Picture, OwnPicture: u.OwnPicture}
}

func failureToProto(f session.Failure) daemonv1.SignInFailure {
	switch f {
	case session.NoFailure:
		return daemonv1.SignInFailure_SIGN_IN_FAILURE_UNSPECIFIED
	case session.Cancelled:
		return daemonv1.SignInFailure_SIGN_IN_FAILURE_CANCELLED
	case session.EmailNotVerified:
		return daemonv1.SignInFailure_SIGN_IN_FAILURE_EMAIL_NOT_VERIFIED
	case session.TimedOut:
		return daemonv1.SignInFailure_SIGN_IN_FAILURE_TIMED_OUT
	default:
		return daemonv1.SignInFailure_SIGN_IN_FAILURE_OTHER
	}
}
