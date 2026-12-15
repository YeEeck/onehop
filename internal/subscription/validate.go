package subscription

import (
	"errors"

	"gopkg.in/yaml.v3"
)

// errUnsupportedSubscription is returned for every structure rejection. It is
// deliberately fixed text: the response body must never leak into an error.
var errUnsupportedSubscription = errors.New("不支持的内容：onehop 只接受 mihomo/Clash YAML 订阅（YAML 映射，且 proxies 为非空列表或 proxy-providers 为非空映射）；HTML 登录/错误页和 base64 通用订阅不会被转换或保存")

// ValidateSubscriptionYAML performs the lightweight structure check used before
// saving a fetched subscription. It accepts a YAML mapping with a non-empty
// proxies list or a non-empty proxy-providers mapping. It never inspects node
// fields, expands providers or makes network requests.
func ValidateSubscriptionYAML(data []byte) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return errUnsupportedSubscription
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return errUnsupportedSubscription
	}
	top := resolveYAMLAlias(doc.Content[0])
	if top == nil || top.Kind != yaml.MappingNode {
		return errUnsupportedSubscription
	}

	for i := 0; i+1 < len(top.Content); i += 2 {
		key := resolveYAMLAlias(top.Content[i])
		value := resolveYAMLAlias(top.Content[i+1])
		if key == nil || value == nil || key.Kind != yaml.ScalarNode {
			continue
		}
		switch key.Value {
		case "proxies":
			if value.Kind == yaml.SequenceNode && len(value.Content) > 0 {
				return nil
			}
		case "proxy-providers":
			if value.Kind == yaml.MappingNode && len(value.Content) > 0 {
				return nil
			}
		}
	}
	return errUnsupportedSubscription
}

func resolveYAMLAlias(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	return node
}
