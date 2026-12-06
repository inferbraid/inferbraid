package kubeclient_test

import (
	"context"
	"testing"

	operatorv1alpha1 "github.com/inferbraid/inferbraid/operator/api/v1alpha1"
	"github.com/inferbraid/inferbraid/operator/internal/kubeclient"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic/fake"
)

func TestClientCreatesAndReadsTypedDeclaration(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := operatorv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme() error: %v", err)
	}
	dynamicClient := fake.NewSimpleDynamicClient(scheme)
	client := kubeclient.New(dynamicClient)
	input := &operatorv1alpha1.Entry{
		TypeMeta: metav1.TypeMeta{
			APIVersion: operatorv1alpha1.GroupVersion.String(),
			Kind:       "Entry",
		},
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "chat"},
	}

	if err := client.Create(context.Background(), input); err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	var got operatorv1alpha1.Entry
	if err := client.Get(context.Background(), "team-a", "Entry", "chat", &got); err != nil {
		t.Fatalf("Get() error: %v", err)
	}
	if got.Name != input.Name || got.Namespace != input.Namespace {
		t.Fatalf("Get() = %#v", got.ObjectMeta)
	}
}

func TestClientUsesStatusSubresource(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := operatorv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme() error: %v", err)
	}
	dynamicClient := fake.NewSimpleDynamicClient(scheme)
	client := kubeclient.New(dynamicClient)
	entry := &operatorv1alpha1.Entry{
		TypeMeta: metav1.TypeMeta{
			APIVersion: operatorv1alpha1.GroupVersion.String(),
			Kind:       "Entry",
		},
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "chat"},
		Status: operatorv1alpha1.DeclarationStatus{
			ObservedGeneration: 2,
			AdminRevision:      "rev-2",
		},
	}
	if err := client.Create(context.Background(), entry); err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	if err := client.UpdateStatus(context.Background(), entry); err != nil {
		t.Fatalf("UpdateStatus() error: %v", err)
	}
	actions := dynamicClient.Actions()
	if len(actions) < 2 || actions[len(actions)-1].GetSubresource() != "status" {
		t.Fatalf("last action did not target status: %#v", actions)
	}
}
