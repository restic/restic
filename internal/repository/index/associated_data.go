package index

import (
	"iter"
	"math/bits"
	"slices"
	"sort"
	"unsafe"

	"github.com/restic/restic/internal/restic"
)

type associatedSetSub[T any] struct {
	value []T
	isSet []uint64
}

func (s *associatedSetSub[T]) hasBit(idx int) bool {
	return s.isSet[uint(idx)>>6]&(1<<(uint(idx)&63)) != 0
}

// AssociatedSet is a memory efficient implementation of a BlobSet that can
// store a small data item for each BlobHandle. It relies on a special property
// of our MasterIndex implementation. A BlobHandle can be permanently identified
// using an offset that never changes as MasterIndex entries cannot be modified (only added).
//
// The AssociatedSet thus can use an array with the size of the MasterIndex to store
// its data. Access to an individual entry is possible by looking up the BlobHandle's
// offset from the MasterIndex.
//
// BlobHandles that are not part of the MasterIndex can be stored by placing them in
// an overflow set that is expected to be empty in the normal case.
type AssociatedSet[T any] struct {
	byType   [restic.NumBlobTypes]associatedSetSub[T]
	overflow map[restic.BlobHandle]T
	idx      *MasterIndex
	count    int // number of set entries stored in byType
}

func NewAssociatedSet[T any](mi *MasterIndex) *AssociatedSet[T] {
	a := AssociatedSet[T]{
		idx: mi,
	}

	for typ := range a.byType {
		if typ == 0 {
			continue
		}
		stableLen := mi.stableLen(restic.BlobType(typ))
		if stableLen == 0 {
			continue
		}
		// index starts counting at 1
		count := int(stableLen) + 1
		a.byType[typ].value = make([]T, count)
		a.byType[typ].isSet = make([]uint64, (count+63)/64)
	}

	return &a
}

func (a *AssociatedSet[T]) Get(bh restic.BlobHandle) (T, bool) {
	if len(a.overflow) > 0 {
		if val, ok := a.overflow[bh]; ok {
			return val, true
		}
	}

	idx := a.idx.blobIndex(bh)
	bt := &a.byType[bh.Type]
	if idx > 0 && idx < len(bt.value) && bt.hasBit(idx) {
		return bt.value[idx], true
	}
	var zero T
	return zero, false
}

func (a *AssociatedSet[T]) Has(bh restic.BlobHandle) bool {
	if len(a.overflow) > 0 {
		if _, ok := a.overflow[bh]; ok {
			return true
		}
	}

	idx := a.idx.blobIndex(bh)
	bt := &a.byType[bh.Type]
	return idx > 0 && idx < len(bt.value) && bt.hasBit(idx)
}

func (a *AssociatedSet[T]) Set(bh restic.BlobHandle, val T) {
	if len(a.overflow) > 0 {
		if _, ok := a.overflow[bh]; ok {
			a.overflow[bh] = val
			return
		}
	}

	idx := a.idx.blobIndex(bh)
	bt := &a.byType[bh.Type]
	if idx <= 0 || idx >= len(bt.value) {
		if a.overflow == nil {
			a.overflow = make(map[restic.BlobHandle]T)
		}
		a.overflow[bh] = val
	} else {
		bt.value[idx] = val
		w, mask := uint(idx)>>6, uint64(1)<<(uint(idx)&63)
		if bt.isSet[w]&mask == 0 {
			bt.isSet[w] |= mask
			a.count++
		}
	}
}

func (a *AssociatedSet[T]) Insert(bh restic.BlobHandle) {
	var zero T
	a.Set(bh, zero)
}

func (a *AssociatedSet[T]) Delete(bh restic.BlobHandle) {
	if len(a.overflow) > 0 {
		if _, ok := a.overflow[bh]; ok {
			delete(a.overflow, bh)
			return
		}
	}

	idx := a.idx.blobIndex(bh)
	bt := &a.byType[bh.Type]
	if idx > 0 && idx < len(bt.value) {
		w, mask := uint(idx)>>6, uint64(1)<<(uint(idx)&63)
		if bt.isSet[w]&mask != 0 {
			bt.isSet[w] &^= mask
			var zero T
			bt.value[idx] = zero
			a.count--
		}
	}
}

type haser interface {
	Has(bh restic.BlobHandle) bool
}

type associatedSetReader interface {
	masterIndex() *MasterIndex
	typeBitset(t restic.BlobType) ([]uint64, int)
	forEachOverflow(func(restic.BlobHandle))
}

func (a *AssociatedSet[T]) masterIndex() *MasterIndex {
	if a == nil {
		return nil
	}
	return a.idx
}

func (a *AssociatedSet[T]) typeBitset(t restic.BlobType) ([]uint64, int) {
	return a.byType[t].isSet, len(a.byType[t].value)
}

func (a *AssociatedSet[T]) forEachOverflow(fn func(restic.BlobHandle)) {
	for k := range a.overflow {
		fn(k)
	}
}

// Intersect returns a new set containing the handles that are present in both sets.
func (a *AssociatedSet[T]) Intersect(other haser) *AssociatedSet[T] {
	return a.combine(other, true)
}

// Sub returns a new set containing all handles that are present in a but not in
// other.
func (a *AssociatedSet[T]) Sub(other haser) *AssociatedSet[T] {
	return a.combine(other, false)
}

func (a *AssociatedSet[T]) combine(other haser, intersect bool) *AssociatedSet[T] {
	result := NewAssociatedSet[T](a.idx)

	o, ok := other.(associatedSetReader)
	if !ok || o.masterIndex() == nil || o.masterIndex() != a.idx {
		for bh, val := range a.All() {
			if other.Has(bh) == intersect {
				result.Set(bh, val)
			}
		}
		return result
	}

	var zero T
	hasValue := unsafe.Sizeof(zero) > 0
	needOverflowCheck := false

	if a.count > 0 {
		for typ := restic.BlobType(1); typ < restic.NumBlobTypes; typ++ {
			aSub := &a.byType[typ]
			rSub := &result.byType[typ]
			bBits, bLen := o.typeBitset(typ)
			if len(aSub.value) > bLen {
				needOverflowCheck = true
			}

			limit := min(len(aSub.isSet), len(rSub.isSet))
			common := min(limit, len(bBits))
			if intersect {
				limit = common
			}
			for w := range limit {
				word := aSub.isSet[w]
				if intersect {
					word &= bBits[w]
				} else if w < common {
					word &^= bBits[w]
				}
				if word == 0 {
					continue
				}
				rSub.isSet[w] = word
				result.count += bits.OnesCount64(word)
				if hasValue {
					base := w << 6
					for word != 0 {
						pos := base + bits.TrailingZeros64(word)
						rSub.value[pos] = aSub.value[pos]
						word &= word - 1
					}
				}
			}
		}
	}

	for k, v := range a.overflow {
		if other.Has(k) == intersect {
			result.Set(k, v)
		}
	}

	// If a covers more index slots than o, an entry stored in a.byType
	// might reside in o.overflow.
	if needOverflowCheck {
		o.forEachOverflow(func(bh restic.BlobHandle) {
			if intersect {
				if val, ok := a.Get(bh); ok {
					result.Set(bh, val)
				}
			} else {
				result.Delete(bh)
			}
		})
	}

	return result
}

func (a *AssociatedSet[T]) Len() int {
	return a.count + len(a.overflow)
}

// resolveBlobIDs resolves HAT positions in mi.idx[0] into blob IDs in batch
// so iterators do not hold index locks across yield calls.
func resolveBlobIDs(mi *MasterIndex, t restic.BlobType, positions []int, out []restic.ID) int {
	mi.idxMutex.RLock()
	defer mi.idxMutex.RUnlock()

	idx0 := mi.idx[0]
	idx0.m.RLock()
	defer idx0.m.RUnlock()

	bl := &idx0.byType[t].blockList
	size := bl.Size()
	n := 0
	for _, pos := range positions {
		if uint(pos) >= size {
			break
		}
		out[n] = bl.Ref(uint(pos)).id
		n++
	}
	return n
}

func (a *AssociatedSet[T]) All() iter.Seq2[restic.BlobHandle, T] {
	return func(yield func(restic.BlobHandle, T) bool) {
		for k, v := range a.overflow {
			if !yield(k, v) {
				return
			}
		}
		if a.count == 0 {
			return
		}

		const batchSize = 256
		var posBatch [batchSize]int
		var idBatch [batchSize]restic.ID

		for typ := restic.BlobType(1); typ < restic.NumBlobTypes; typ++ {
			bt := &a.byType[typ]
			if len(bt.isSet) == 0 {
				continue
			}

			batchLen := 0
			for wIdx, word := range bt.isSet {
				if word == 0 {
					continue
				}
				base := wIdx << 6
				for word != 0 {
					posBatch[batchLen] = base + bits.TrailingZeros64(word)
					batchLen++
					word &= word - 1
					if batchLen == batchSize {
						resolved := resolveBlobIDs(a.idx, typ, posBatch[:batchLen], idBatch[:batchLen])
						for i := range resolved {
							if !yield(restic.BlobHandle{Type: typ, ID: idBatch[i]}, bt.value[posBatch[i]]) {
								return
							}
						}
						batchLen = 0
					}
				}
			}
			if batchLen > 0 {
				resolved := resolveBlobIDs(a.idx, typ, posBatch[:batchLen], idBatch[:batchLen])
				for i := range resolved {
					if !yield(restic.BlobHandle{Type: typ, ID: idBatch[i]}, bt.value[posBatch[i]]) {
						return
					}
				}
			}
		}
	}
}

func (a *AssociatedSet[T]) Keys() iter.Seq[restic.BlobHandle] {
	return func(yield func(restic.BlobHandle) bool) {
		for bh := range a.All() {
			if !yield(bh) {
				return
			}
		}
	}
}

func (a *AssociatedSet[T]) String() string {
	list := restic.BlobHandles(slices.Collect(a.Keys()))
	sort.Sort(list)

	str := list.String()
	if len(str) < 2 {
		return "{}"
	}

	return "{" + str[1:len(str)-1] + "}"
}
