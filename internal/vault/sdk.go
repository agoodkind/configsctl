package vault

import (
	"context"
	"runtime"

	onepassword "github.com/1password/onepassword-sdk-go"
)

type sdkBackend struct{ client *onepassword.Client }

func newBackend(ctx context.Context, token string) (sdkBackend, error) {
	client, err := onepassword.NewClient(
		ctx,
		onepassword.WithServiceAccountToken(token),
		onepassword.WithIntegrationInfo("configsctl", "1"),
	)
	if err != nil {
		return sdkBackend{}, errAuthentication
	}

	return sdkBackend{client: client}, nil
}

func (s sdkBackend) Resolve(ctx context.Context, reference string) (string, error) {
	value, err := s.client.Secrets().Resolve(ctx, reference)
	runtime.KeepAlive(s.client)
	if err != nil {
		return "", errResolve
	}

	return value, nil
}

func (s sdkBackend) ResolveAll(
	ctx context.Context,
	references []string,
) (onepassword.ResolveAllResponse, error) {
	response, err := s.client.Secrets().ResolveAll(ctx, references)
	runtime.KeepAlive(s.client)
	if err != nil {
		return onepassword.ResolveAllResponse{}, errResolve
	}

	return response, nil
}

func (s sdkBackend) Get(ctx context.Context, vaultID, itemID string) (onepassword.Item, error) {
	item, err := s.client.Items().Get(ctx, vaultID, itemID)
	runtime.KeepAlive(s.client)
	if err != nil {
		return onepassword.Item{}, errReadItem
	}

	return item, nil
}

func (s sdkBackend) Put(ctx context.Context, item onepassword.Item) (onepassword.Item, error) {
	updated, err := s.client.Items().Put(ctx, item)
	runtime.KeepAlive(s.client)
	if err != nil {
		return onepassword.Item{}, errWriteItem
	}

	return updated, nil
}
