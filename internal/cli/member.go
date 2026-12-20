package cli

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/tiny-systems/tiny/internal/roles"
)

func newMemberCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "member",
		Short: "Give a person a member's key to this greenhouse, or take it back",
		Long: "A member's key is a kubeconfig file for one person. With it she can start and\n" +
			"work with her own helpers, answer cards and send requests, and read the rest of\n" +
			"the greenhouse. kubectl with this file can't change settings or anyone else's\n" +
			"helpers, read stored keys, or hand out keys: the cluster refuses it, whatever tool\n" +
			"holds the file. Taking a key back stops the file at once; her helpers stay hers.",
	}
	var out string
	add := &cobra.Command{
		Use:   "add <name> [-o <file>]",
		Short: "Make a member's key for a person",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := roles.ValidMemberName(name); err != nil {
				return err
			}
			k, err := sessionKube()
			if err != nil {
				return err
			}
			if err := confirmTarget(fmt.Sprintf("Make a member's key for %s on", name)); err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			key, err := newStore(k).AddMember(ctx, name)
			if err != nil {
				return err
			}
			path := memberKeyPath(name, out)
			if err := writeKeyFile(path, key.Kubeconfig); err != nil {
				// The key exists but nobody holds it: take it back so the
				// next try starts clean.
				_ = newStore(k).RemoveMember(ctx, name)
				return err
			}
			fmt.Printf("  ✓ %s's key: %s\n", name, path)
			fmt.Printf("    valid until %s, or until you take it back (tiny member rm %s)\n",
				key.Expires.Local().Format("2 Jan 2006"), name)
			fmt.Println("    kubectl with this file can't change settings or anyone else's helpers")
			return nil
		},
	}
	add.Flags().StringVarP(&out, "output", "o", "", "where to write the key (default ./<name>.kubeconfig)")
	rm := &cobra.Command{
		Use:   "rm <name>",
		Short: "Take a person's key back; her helpers stay",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			k, err := sessionKube()
			if err != nil {
				return err
			}
			if err := confirmTarget(fmt.Sprintf("Take back %s's key on", name)); err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			if err := newStore(k).RemoveMember(ctx, name); err != nil {
				return err
			}
			fmt.Printf("  ✓ %s's key no longer works; her helpers stay\n", name)
			return nil
		},
	}
	cmd.AddCommand(add, rm)
	return cmd
}

// memberKeyPath is where tiny member add writes name's key.
func memberKeyPath(name, out string) string {
	if out != "" {
		return out
	}
	return name + ".kubeconfig"
}

// writeKeyFile writes a key readable by its owner alone, refusing to
// overwrite a file already there.
func writeKeyFile(path string, raw []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if os.IsExist(err) {
		return fmt.Errorf("%s already exists; pass -o to write the key elsewhere", path)
	}
	if err != nil {
		return fmt.Errorf("write the key: %w", err)
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return fmt.Errorf("write the key: %w", err)
	}
	return f.Close()
}
