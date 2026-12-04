package repository

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/repositorywire"
)

func (r Registry) nodeRepoGet(ctx context.Context, info ProviderInfo, remote string, check bool) (Parsed, error) {
	host, _ := RemoteHost(remote) // ParseProvider checked the remote against the provider.
	out, err := callNodeAdapter[repositorywire.AdapterRepoGetResult](ctx, r.NodeAdapters, info.ID, []string{host}, repositorywire.AdapterOpRepoGet,
		repositorywire.AdapterRepoGetParams{URL: remote, Check: check})
	if err != nil {
		return Parsed{}, err
	}
	parsed := Parsed{
		Identity:     Identity{Provider: info.ID, InstanceURL: out.InstanceURL, Path: out.Path, CanonicalURL: out.CanonicalURL},
		ProviderName: info.Name,
		DisplayName:  out.DisplayName,
	}
	if out.CloneURL != out.CanonicalURL {
		parsed.CloneURL = out.CloneURL
	}
	return parsed, nil
}

func (r Registry) nodeLinkResolve(ctx context.Context, repo Identity, in LinkInput) (repositorywire.AdapterLinkResolveResult, error) {
	if err := CheckLinkInput(in); err != nil {
		return repositorywire.AdapterLinkResolveResult{}, err
	}
	info, _, err := r.Provider(ctx, "", repo.Provider)
	if err != nil {
		return repositorywire.AdapterLinkResolveResult{}, err
	}
	if _, err := CheckParseAnswer(info, ParseAnswer{InstanceURL: repo.InstanceURL, Path: repo.Path, CanonicalURL: repo.CanonicalURL}); err != nil {
		return repositorywire.AdapterLinkResolveResult{}, Problem("link_repository_mismatch")
	}
	host, _ := RemoteHost(repo.InstanceURL)
	hosts := []string{host}
	if in.URL != "" {
		if err := CheckProviderRemote(info, in.URL); err != nil {
			return repositorywire.AdapterLinkResolveResult{}, Problem("link_repository_mismatch")
		}
		if linkHost, _ := RemoteHost(in.URL); linkHost != host {
			hosts = append(hosts, linkHost)
		}
	}
	return callNodeAdapter[repositorywire.AdapterLinkResolveResult](ctx, r.NodeAdapters, info.ID, hosts, repositorywire.AdapterOpLinkResolve,
		repositorywire.AdapterLinkResolveParams{Repo: repo, URL: in.URL, Kind: repositorywire.AdapterLinkKind(in.Kind), Number: in.Number})
}

func callNodeAdapter[Result, Params any](ctx context.Context, nodes NodeAdapters, provider string, hosts []string, op repositorywire.AdapterOp, params Params) (Result, error) {
	var out Result
	if nodes == nil {
		return out, missingProvider(provider)
	}
	id, _ := repositorywire.SplitNodeAdapterProvider(provider)
	encoded, err := json.Marshal(params)
	if err != nil {
		return out, err
	}
	req := repositorywire.AdapterCallRequest{AdapterID: repositorywire.AdapterID(id), Op: op, Params: encoded}
	registration, reply, err := nodes.CallAdapter(ctx, hosts, req)
	if err != nil {
		return out, err
	}
	if !reply.OK {
		if reply.Error == nil || !reply.Error.Code.Valid() || len(reply.Data) != 0 {
			return out, &AnswerError{Why: "invalid adapter error response"}
		}
		return out, nodeAdapterError(registration.Name, *reply.Error)
	}
	if reply.Error != nil {
		return out, &AnswerError{Why: "adapter success also contains an error"}
	}
	data, err := repositorywire.CheckAdapterData(registration, req, reply.Data)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, &AnswerError{Why: "invalid adapter result"}
	}
	return out, nil
}

func nodeAdapterError(name string, err repositorywire.AdapterError) *ProviderError {
	code := "failed"
	switch err.Code {
	case repositorywire.AdapterErrorNotFound, repositorywire.AdapterErrorNotSignedIn, repositorywire.AdapterErrorRefused:
		code = string(err.Code)
	}
	return &ProviderError{Code: code, Provider: name, Why: repositorywire.OneLine(err.Message, 200), SourceKind: repositorywire.ProviderSourceNodeAdapter}
}
