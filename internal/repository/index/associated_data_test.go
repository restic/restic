package index

import (
	"context"
	"math/rand"
	"slices"
	"testing"

	"github.com/restic/restic/internal/repository/crypto"
	"github.com/restic/restic/internal/repository/pack"
	"github.com/restic/restic/internal/restic"
	"github.com/restic/restic/internal/test"
)

type noopSaver struct{}

func (n *noopSaver) Connections() uint {
	return 2
}
func (n *noopSaver) SaveUnpacked(_ context.Context, _ restic.FileType, buf []byte) (restic.ID, error) {
	return restic.Hash(buf), nil
}

func makeFakePackedBlob() (restic.BlobHandle, *pack.PackedBlob) {
	bh := restic.NewRandomBlobHandle()
	pb := &pack.PackedBlob{
		Pack: restic.NewRandomID(),
		Blob: pack.Blob{
			BlobHandle: bh,
			Length:     uint(crypto.CiphertextLength(10)),
			Offset:     0,
		},
	}
	return bh, pb
}

func list(bs *AssociatedSet[uint8]) restic.BlobHandles {
	return restic.BlobHandles(slices.Collect(bs.Keys()))
}

func TestAssociatedSet(t *testing.T) {
	bh, blob := makeFakePackedBlob()

	mi := NewMasterIndex()
	test.OK(t, mi.StorePack(context.TODO(), blob.PackID(), pack.Blobs{blob.Blob}, &noopSaver{}))
	test.OK(t, mi.Flush(context.TODO(), &noopSaver{}))

	bs := NewAssociatedSet[uint8](mi)
	test.Equals(t, bs.Len(), 0)
	test.Equals(t, list(bs), restic.BlobHandles(nil))

	// check non existent
	test.Equals(t, bs.Has(bh), false)
	_, ok := bs.Get(bh)
	test.Equals(t, false, ok)

	// test insert
	bs.Insert(bh)
	test.Equals(t, bs.Has(bh), true)
	test.Equals(t, bs.Len(), 1)
	test.Equals(t, list(bs), restic.BlobHandles{bh})
	test.Equals(t, 0, len(bs.overflow))

	// test set
	bs.Set(bh, 42)
	test.Equals(t, bs.Has(bh), true)
	test.Equals(t, bs.Len(), 1)
	val, ok := bs.Get(bh)
	test.Equals(t, true, ok)
	test.Equals(t, uint8(42), val)

	s := bs.String()
	test.Assert(t, len(s) > 10, "invalid string: %v", s)

	// test remove
	bs.Delete(bh)
	test.Equals(t, bs.Len(), 0)
	test.Equals(t, bs.Has(bh), false)
	test.Equals(t, list(bs), restic.BlobHandles(nil))

	test.Equals(t, "{}", bs.String())

	// test set
	bs.Set(bh, 43)
	test.Equals(t, bs.Has(bh), true)
	test.Equals(t, bs.Len(), 1)
	val, ok = bs.Get(bh)
	test.Equals(t, true, ok)
	test.Equals(t, uint8(43), val)
	test.Equals(t, 0, len(bs.overflow))
	// test update
	bs.Set(bh, 44)
	val, ok = bs.Get(bh)
	test.Equals(t, true, ok)
	test.Equals(t, uint8(44), val)
	test.Equals(t, 0, len(bs.overflow))

	// test overflow blob
	of := restic.NewRandomBlobHandle()
	test.Equals(t, false, bs.Has(of))
	// set
	bs.Set(of, 7)
	test.Equals(t, 1, len(bs.overflow))
	test.Equals(t, bs.Len(), 2)
	// get
	val, ok = bs.Get(of)
	test.Equals(t, true, ok)
	test.Equals(t, uint8(7), val)
	test.Equals(t, list(bs), restic.BlobHandles{of, bh})
	// update
	bs.Set(of, 8)
	val, ok = bs.Get(of)
	test.Equals(t, true, ok)
	test.Equals(t, uint8(8), val)
	test.Equals(t, 1, len(bs.overflow))
	// delete
	bs.Delete(of)
	test.Equals(t, bs.Len(), 1)
	test.Equals(t, bs.Has(of), false)
	test.Equals(t, list(bs), restic.BlobHandles{bh})
	test.Equals(t, 0, len(bs.overflow))
}

func TestAssociatedSetWithExtendedIndex(t *testing.T) {
	_, blob := makeFakePackedBlob()

	mi := NewMasterIndex()
	test.OK(t, mi.StorePack(context.TODO(), blob.PackID(), pack.Blobs{blob.Blob}, &noopSaver{}))
	test.OK(t, mi.Flush(context.TODO(), &noopSaver{}))

	bs := NewAssociatedSet[uint8](mi)

	// add new blobs to index after building the set
	of, blob2 := makeFakePackedBlob()
	test.OK(t, mi.StorePack(context.TODO(), blob2.PackID(), pack.Blobs{blob2.Blob}, &noopSaver{}))
	test.OK(t, mi.Flush(context.TODO(), &noopSaver{}))

	// non-existent
	test.Equals(t, false, bs.Has(of))
	// set
	bs.Set(of, 5)
	test.Equals(t, 1, len(bs.overflow))
	test.Equals(t, bs.Len(), 1)
	// get
	val, ok := bs.Get(of)
	test.Equals(t, true, ok)
	test.Equals(t, uint8(5), val)
	test.Equals(t, list(bs), restic.BlobHandles{of})
	// update
	bs.Set(of, 8)
	val, ok = bs.Get(of)
	test.Equals(t, true, ok)
	test.Equals(t, uint8(8), val)
	test.Equals(t, 1, len(bs.overflow))
	// delete
	bs.Delete(of)
	test.Equals(t, bs.Len(), 0)
	test.Equals(t, bs.Has(of), false)
	test.Equals(t, list(bs), restic.BlobHandles(nil))
	test.Equals(t, 0, len(bs.overflow))
}

func TestAssociatedSetIntersectAndSub(t *testing.T) {
	mi := NewMasterIndex()
	saver := &noopSaver{}

	bh1, blob1 := makeFakePackedBlob()
	bh2, blob2 := makeFakePackedBlob()
	bh3, blob3 := makeFakePackedBlob()
	bh4, blob4 := makeFakePackedBlob()

	test.OK(t, mi.StorePack(context.TODO(), blob1.PackID(), pack.Blobs{blob1.Blob}, saver))
	test.OK(t, mi.StorePack(context.TODO(), blob2.PackID(), pack.Blobs{blob2.Blob}, saver))
	test.OK(t, mi.StorePack(context.TODO(), blob3.PackID(), pack.Blobs{blob3.Blob}, saver))
	test.OK(t, mi.StorePack(context.TODO(), blob4.PackID(), pack.Blobs{blob4.Blob}, saver))
	test.OK(t, mi.Flush(context.TODO(), saver))

	t.Run("Intersect", func(t *testing.T) {
		bs1, bs2 := NewAssociatedSet[uint8](mi), NewAssociatedSet[uint8](mi)
		test.Equals(t, bs1.Intersect(bs2).Len(), 0)

		bs1, bs2 = NewAssociatedSet[uint8](mi), NewAssociatedSet[uint8](mi)
		bs1.Set(bh1, 10)
		bs2.Set(bh2, 20)
		test.Equals(t, bs1.Intersect(bs2).Len(), 0)

		bs1, bs2 = NewAssociatedSet[uint8](mi), NewAssociatedSet[uint8](mi)
		bs1.Set(bh3, 40)
		bs2.Set(bh3, 50)
		bs2.Set(bh4, 60)
		result := bs1.Intersect(bs2)
		test.Equals(t, result.Len(), 1)
		val, _ := result.Get(bh3)
		test.Equals(t, uint8(40), val)

		bs1, bs2 = NewAssociatedSet[uint8](mi), NewAssociatedSet[uint8](mi)
		bs1.Set(bh3, 40)
		bs1.Set(bh4, 70)
		bs2.Set(bh3, 50)
		bs2.Set(bh4, 60)
		result = bs1.Intersect(bs2)
		test.Equals(t, result.Len(), 2)
		val, _ = result.Get(bh3)
		test.Equals(t, uint8(40), val)
		val, _ = result.Get(bh4)
		test.Equals(t, uint8(70), val)
	})

	t.Run("Sub", func(t *testing.T) {
		bs1, bs2 := NewAssociatedSet[uint8](mi), NewAssociatedSet[uint8](mi)
		test.Equals(t, bs1.Sub(bs2).Len(), 0)

		bs1, bs2 = NewAssociatedSet[uint8](mi), NewAssociatedSet[uint8](mi)
		bs1.Set(bh1, 10)
		bs1.Set(bh2, 20)
		bs2.Set(bh3, 30)
		result := bs1.Sub(bs2)
		test.Equals(t, result.Len(), 2)
		val, _ := result.Get(bh1)
		test.Equals(t, uint8(10), val)
		val, _ = result.Get(bh2)
		test.Equals(t, uint8(20), val)

		bs1, bs2 = NewAssociatedSet[uint8](mi), NewAssociatedSet[uint8](mi)
		bs1.Set(bh1, 10)
		bs1.Set(bh2, 20)
		bs1.Set(bh3, 40)
		bs2.Set(bh2, 50)
		result = bs1.Sub(bs2)
		test.Equals(t, result.Len(), 2)
		test.Assert(t, result.Has(bh1) && result.Has(bh3) && !result.Has(bh2), "only bh1 and bh3 should be in result")

		bs1, bs2 = NewAssociatedSet[uint8](mi), NewAssociatedSet[uint8](mi)
		bs1.Set(bh1, 60)
		bs2.Set(bh1, 70)
		bs2.Set(bh2, 80)
		test.Equals(t, bs1.Sub(bs2).Len(), 0)
	})
}

func TestAssociatedSetBatchAndTypes(t *testing.T) {
	mi, saver := NewMasterIndex(), &noopSaver{}
	addBlobs := func(typ restic.BlobType, n int) ([]restic.BlobHandle, pack.Blobs) {
		handles, blobs := make([]restic.BlobHandle, n), make(pack.Blobs, n)
		for i := range n {
			handles[i] = restic.BlobHandle{Type: typ, ID: restic.NewRandomID()}
			blobs[i] = pack.Blob{BlobHandle: handles[i], Length: 10, Offset: uint(i * 10)}
		}
		test.OK(t, mi.StorePack(context.TODO(), restic.NewRandomID(), blobs, saver))
		return handles, blobs
	}

	dataHandles, dataBlobs := addBlobs(restic.DataBlob, 300)
	treeHandles, _ := addBlobs(restic.TreeBlob, 70)
	// Duplicate dataHandles[0] in another pack to ensure All()/Len() don't double-count.
	test.OK(t, mi.StorePack(context.TODO(), restic.NewRandomID(), pack.Blobs{dataBlobs[0]}, saver))
	test.OK(t, mi.Flush(context.TODO(), saver))

	bs := NewAssociatedSet[uint8](mi)
	for _, list := range [][]restic.BlobHandle{dataHandles, treeHandles} {
		for i, bh := range list {
			bs.Set(bh, uint8(i%251+1))
		}
	}
	bs.Set(dataHandles[0], 99) // overwrite must not change count
	test.Equals(t, 370, bs.Len())

	for _, bh := range []restic.BlobHandle{dataHandles[63], dataHandles[63], dataHandles[64], treeHandles[64]} {
		bs.Delete(bh)
	}
	test.Equals(t, 367, bs.Len())

	seen := make(map[restic.BlobHandle]uint8, 367)
	for bh, v := range bs.All() {
		test.Assert(t, seen[bh] == 0, "duplicate handle yielded: %v", bh)
		seen[bh] = v
		test.Assert(t, len(mi.Lookup(bh)) >= 1, "expected handle %v in index", bh) // must not deadlock
	}
	test.Equals(t, 367, len(seen))
	test.Equals(t, uint8(99), seen[dataHandles[0]])

	for _, stopAt := range []int{1, 256, 257} {
		n := 0
		for range bs.All() {
			if n++; n == stopAt {
				break
			}
		}
		test.Equals(t, stopAt, n)
	}
}

func TestAssociatedSetIntersectSubOverflowAndGrowth(t *testing.T) {
	mi, saver := NewMasterIndex(), &noopSaver{}
	storeOne := func() restic.BlobHandle {
		bh, blob := makeFakePackedBlob()
		test.OK(t, mi.StorePack(context.TODO(), blob.PackID(), pack.Blobs{blob.Blob}, saver))
		test.OK(t, mi.Flush(context.TODO(), saver))
		return bh
	}

	bhInit := storeOne()
	older := NewAssociatedSet[uint8](mi)
	bhLater := storeOne()
	newer := NewAssociatedSet[uint8](mi)
	bhOverflow := restic.NewRandomBlobHandle()

	for i, bh := range []restic.BlobHandle{bhInit, bhLater, bhOverflow} {
		older.Set(bh, uint8(i+1))
		newer.Set(bh, uint8((i+1)*10))
	}

	// Both directions across mismatched byType sizes + overflow.
	inter, interRev := newer.Intersect(older), older.Intersect(newer)
	test.Equals(t, 3, inter.Len())
	test.Equals(t, 3, interRev.Len())
	v1, ok1 := inter.Get(bhLater)
	v2, ok2 := interRev.Get(bhLater)
	test.Assert(t, ok1 && v1 == 20 && ok2 && v2 == 2, "got (%v,%v) (%v,%v)", v1, ok1, v2, ok2)
	test.Equals(t, 0, newer.Sub(older).Len())
	test.Equals(t, 0, older.Sub(newer).Len())

	// Cross-type AssociatedSet[struct{}], different MasterIndex, plain BlobSet, and typed-nil fallbacks.
	structSet := NewAssociatedSet[struct{}](mi)
	structSet.Insert(bhLater)
	test.Equals(t, 1, newer.Intersect(structSet).Len())
	test.Equals(t, 2, newer.Sub(structSet).Len())

	otherSet := NewAssociatedSet[uint8](NewMasterIndex())
	otherSet.Set(bhInit, 1)
	test.Equals(t, 1, newer.Intersect(otherSet).Len())
	test.Equals(t, 2, newer.Sub(otherSet).Len())

	blobSet := restic.NewBlobSet(bhInit, bhOverflow)
	test.Equals(t, 2, newer.Intersect(blobSet).Len())
	sub := newer.Sub(blobSet)
	test.Equals(t, 1, sub.Len())
	test.Equals(t, true, sub.Has(bhLater))

	var typedNil *AssociatedSet[uint8]
	test.Equals(t, 0, NewAssociatedSet[uint8](mi).Intersect(typedNil).Len())
	test.Equals(t, 0, NewAssociatedSet[uint8](mi).Sub(typedNil).Len())
}

func BenchmarkAssociatedSet(b *testing.B) {
	rng := rand.New(rand.NewSource(0))
	const packfiles, blobsPerPack = 50000, 9
	idx := NewIndex()
	idx.Preallocate(restic.DataBlob, packfiles*blobsPerPack)
	handles := make([]restic.BlobHandle, 0, packfiles*blobsPerPack)
	blobs := make(pack.Blobs, blobsPerPack)
	for range packfiles {
		var packID restic.ID
		rng.Read(packID[:])
		for i := range blobs {
			var id restic.ID
			rng.Read(id[:])
			bh := restic.BlobHandle{Type: restic.DataBlob, ID: id}
			blobs[i] = pack.Blob{BlobHandle: bh, Length: 1 << 20, Offset: uint(i) << 20}
			handles = append(handles, bh)
		}
		idx.StorePack(packID, blobs)
	}
	idx.Finalize()
	var idxID restic.ID
	rng.Read(idxID[:])
	test.OK(b, idx.SetID(idxID))
	mi := NewMasterIndex()
	mi.Insert(idx)
	test.OK(b, mi.MergeFinalIndexes())

	sparseSet := NewAssociatedSet[struct{}](mi)
	for i := range 1000 {
		sparseSet.Insert(handles[i*100])
	}
	halfSetA, halfSetB := NewAssociatedSet[struct{}](mi), NewAssociatedSet[struct{}](mi)
	for i, bh := range handles {
		if i%2 == 0 {
			halfSetA.Insert(bh)
		}
		if i%3 != 0 {
			halfSetB.Insert(bh)
		}
	}
	wantHalf, sampleHandles := (len(handles)+1)/2, handles[:1000]

	b.Run("Alloc", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if NewAssociatedSet[struct{}](mi) == nil {
				b.Fatal("nil set")
			}
		}
	})
	b.Run("Len", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if got := halfSetA.Len(); got != wantHalf {
				b.Fatalf("got %d, want %d", got, wantHalf)
			}
		}
	})
	b.Run("All_Sparse", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			n := 0
			for range sparseSet.All() {
				n++
			}
			if n != 1000 {
				b.Fatalf("got %d, want 1000", n)
			}
		}
	})
	b.Run("All_Half", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			n := 0
			for range halfSetA.All() {
				n++
			}
			if n != wantHalf {
				b.Fatalf("got %d, want %d", n, wantHalf)
			}
		}
	})
	benchSet := func(name string, op func(haser) *AssociatedSet[struct{}]) {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if op(halfSetB) == nil {
					b.Fatal("nil result")
				}
			}
		})
	}
	benchSet("Intersect", halfSetA.Intersect)
	benchSet("Sub", halfSetA.Sub)
	b.Run("Has", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			found := 0
			for _, bh := range sampleHandles {
				if halfSetA.Has(bh) {
					found++
				}
			}
			if found != 500 {
				b.Fatalf("got %d, want 500", found)
			}
		}
	})
}
