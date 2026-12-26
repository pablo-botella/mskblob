/*
 * test_hbmskblob.prg — exercises the Harbour wrapper against a blob.
 *   hbmk2 test_hbmskblob.hbp
 *   test_hbmskblob <file.blob> [pattern]
 * Prints the header — with the blob's time when it carries one — and lists the
 * entries, with the mime of those that declare one; streams each
 * one through MskBlobReadBytes and checks the bytes against MskBlobReadAll and
 * the crc32. It also checks the shape of the item array (8 positions, the mime
 * a string), that an array of the older 7-position shape is still accepted,
 * the shape of the header array (7 positions, the time a number) and the names
 * of the resource-type flags. Then it opens the same file again through
 * MskBlobOpenReader, with a codeblock that reads it with FSeek / FRead, and
 * checks that this second handle gives the same header, entries and bytes —
 * nested blobs included — that opening takes two reads, and that a codeblock
 * that fails is reported. Exit code 0 when all good.
 */
#include "mskblob.ch"
#include "fileio.ch"

PROCEDURE Main( cBlob, cPattern )
   LOCAL hBlob, aHdr, aItem, aOld, cAll, cChunk, cStream, nBad := 0, nSeen := 0, nMime := 0

   IF Empty( cBlob )
      ? "usage: test_hbmskblob <file.blob> [pattern]"
      ErrorLevel( 2 )
      RETURN
   ENDIF

   hBlob := MskBlobOpen( cBlob )
   IF hBlob == NIL
      ? "cannot open", cBlob
      ErrorLevel( 1 )
      RETURN
   ENDIF

   aHdr := MskBlobHeader( hBlob )
   ? aHdr[ MSKBLOB_HDR_ID ], aHdr[ MSKBLOB_HDR_COUNT ], "entries", aHdr[ MSKBLOB_HDR_DATASIZE ], "bytes", ;
     "nocase=" + iif( aHdr[ MSKBLOB_HDR_NOCASE ], "true", "false" )
   // The time is the 7th position: Unix seconds, 0 when the blob carries no date.
   IF Len( aHdr ) != 7 .OR. !HB_ISNUMERIC( aHdr[ MSKBLOB_HDR_TIME ] ) .OR. aHdr[ MSKBLOB_HDR_TIME ] < 0
      ? "BAD HEADER ARRAY"
      nBad++
   ELSEIF aHdr[ MSKBLOB_HDR_TIME ] != 0
      ? "time:", hb_ntos( aHdr[ MSKBLOB_HDR_TIME ] ), "(Unix seconds)"
   ENDIF
   ? "data region:", iif( MskBlobVerifyAll( hBlob ), "ok", "CRC MISMATCH" )
   ?

   aItem := MskBlobFindFirst( hBlob, cPattern )
   DO WHILE aItem != NIL
      nSeen++
      // Stream in small chunks, the ReadFile way, and compare with the whole copy.
      cStream := ""
      DO WHILE Len( cChunk := MskBlobReadBytes( hBlob, aItem, 1000 ) ) > 0
         cStream += cChunk
      ENDDO
      cAll := MskBlobReadAll( hBlob, aItem )
      ? PadR( iif( Empty( aItem[ MSKBLOB_ITEM_URL ] ), aItem[ MSKBLOB_ITEM_KEY ], aItem[ MSKBLOB_ITEM_URL ] ), 40 ), ;
        Str( aItem[ MSKBLOB_ITEM_SIZE ], 10 ), ;
        PadR( MskBlobRestypeNames( aItem[ MSKBLOB_ITEM_RESTYPE ] ), 20 ), ;
        iif( MskBlobVerify( hBlob, aItem ), "crc ok ", "CRC BAD" ), ;
        iif( cAll != NIL .AND. cStream == cAll .AND. Len( cAll ) == aItem[ MSKBLOB_ITEM_SIZE ], "stream ok", "STREAM MISMATCH" )
      IF cAll == NIL .OR. !( cStream == cAll ) .OR. !MskBlobVerify( hBlob, aItem )
         nBad++
      ENDIF

      // The mime is the 8th position: a string, empty when the entry declares none.
      IF Len( aItem ) != 8 .OR. !HB_ISSTRING( aItem[ MSKBLOB_ITEM_MIME ] )
         ?? "  BAD ITEM ARRAY"
         nBad++
      ELSEIF !Empty( aItem[ MSKBLOB_ITEM_MIME ] )
         ?? "  mime=" + aItem[ MSKBLOB_ITEM_MIME ]
         nMime++
      ENDIF

      // An item array of the older shape, without the mime, still reads the entry.
      aOld := ASize( AClone( aItem ), 7 )
      IF !( MskBlobReadAll( hBlob, aOld ) == cAll ) .OR. !MskBlobVerify( hBlob, aOld )
         ?? "  7-POSITION ARRAY REFUSED"
         nBad++
      ENDIF
      aItem := MskBlobFindNext( hBlob )
   ENDDO
   MskBlobFindClose( hBlob )

   // Exact lookup of the first entry by key, then by url.
   aItem := MskBlobFindFirst( hBlob )
   IF aItem != NIL
      IF MskBlobFind( hBlob, aItem[ MSKBLOB_ITEM_KEY ] ) == NIL .AND. MskBlobFind( hBlob, aItem[ MSKBLOB_ITEM_URL ] ) == NIL
         ? "MskBlobFind failed for", aItem[ MSKBLOB_ITEM_KEY ]
         nBad++
      ENDIF
   ENDIF
   MskBlobFindClose( hBlob )

   // Flag names, every flag at once: the longest string the wrapper returns.
   IF !( MskBlobRestypeNames( hb_bitOr( MSKBLOB_STATIC, MSKBLOB_TPL, MSKBLOB_PARSE, MSKBLOB_RSP, MSKBLOB_NOMUX, ;
                                        MSKBLOB_MSKBLOB, MSKBLOB_AUTO, MSKBLOB_PATCH ) ) == ;
         "static,tpl,parse,rsp,nomux,mskblob,auto,mskblobpatch" ) .OR. ;
      !( MskBlobRestypeNames( hb_bitOr( MSKBLOB_PATCH, MSKBLOB_NOMUX ) ) == "nomux,mskblobpatch" ) .OR. ;
      !( MskBlobRestypeNames( 0 ) == "" )
      ? "MskBlobRestypeNames gives the wrong names"
      nBad++
   ENDIF

   nBad += ReaderCheck( cBlob, hBlob )

   ?
   ? nSeen, "entries,", nMime, "with a mime,", nBad, "bad"
   MskBlobClose( hBlob )
   ErrorLevel( iif( nBad == 0, 0, 1 ) )

   RETURN

// ReaderCheck opens cBlob through a codeblock and compares it, entry by entry,
// with hBlob, the same file opened by path. Returns the number of failures.
STATIC FUNCTION ReaderCheck( cBlob, hBlob )
   LOCAL nFile := FOpen( cBlob, FO_READ + FO_SHARED ), nSize := hb_FSize( cBlob )
   LOCAL nCalls := 0, lFail := .F., nBad := 0, nSeen := 0, n
   LOCAL hRead, aHdr, aHdrRead, aItem, aRead, cAll, cChunk, cStream, hChild, hChildRead, cOut
   LOCAL bRead := {| nOffset, nLen | nCalls++, iif( lFail, NIL, ( FSeek( nFile, nOffset, FS_SET ), hb_FReadLen( nFile, nLen ) ) ) }

   IF nFile == F_ERROR
      ? "READER: cannot open", cBlob
      RETURN 1
   ENDIF
   hRead := MskBlobOpenReader( bRead, nSize )
   IF hRead == NIL
      ? "READER: MskBlobOpenReader failed"
      FClose( nFile )
      RETURN 1
   ENDIF
   IF nCalls != 2
      ? "READER: opening took", nCalls, "reads, not 2 (header, index)"
      nBad++
   ENDIF

   aHdr := MskBlobHeader( hBlob )
   aHdrRead := MskBlobHeader( hRead )
   FOR n := 1 TO Len( aHdr )
      IF !( aHdr[ n ] == aHdrRead[ n ] )
         ? "READER: header position", n, "differs"
         nBad++
      ENDIF
   NEXT
   IF !MskBlobVerifyAll( hRead )
      ? "READER: data region CRC MISMATCH"
      nBad++
   ENDIF

   aItem := MskBlobFindFirst( hBlob )
   aRead := MskBlobFindFirst( hRead )
   DO WHILE aItem != NIL .AND. aRead != NIL
      nSeen++
      FOR n := 1 TO Len( aItem )
         IF !( aItem[ n ] == aRead[ n ] )
            ? "READER: entry", nSeen, "position", n, "differs"
            nBad++
         ENDIF
      NEXT
      cAll := MskBlobReadAll( hBlob, aItem )
      IF !( MskBlobReadAll( hRead, aRead ) == cAll ) .OR. !MskBlobVerify( hRead, aRead )
         ? "READER: entry", nSeen, "reads other bytes"
         nBad++
      ENDIF
      cStream := ""
      DO WHILE Len( cChunk := MskBlobReadBytes( hRead, aRead, 1000 ) ) > 0
         cStream += cChunk
      ENDDO
      IF !( cStream == cAll )
         ? "READER: entry", nSeen, "streams other bytes"
         nBad++
      ENDIF
      // A part from the middle.
      IF Len( cAll ) >= 8
         MskBlobReadSeek( hRead, aRead, Int( Len( cAll ) / 2 ) )
         IF !( MskBlobReadBytes( hRead, aRead, 5 ) == SubStr( cAll, Int( Len( cAll ) / 2 ) + 1, 5 ) )
            ? "READER: entry", nSeen, "reads other bytes from the middle"
            nBad++
         ENDIF
      ENDIF
      // A nested blob opens from either handle, and is the same blob.
      IF hb_bitAnd( aItem[ MSKBLOB_ITEM_RESTYPE ], MSKBLOB_MSKBLOB ) != 0
         hChild := MskBlobOpenNested( hBlob, aItem )
         hChildRead := MskBlobOpenNested( hRead, aRead )
         IF hChild == NIL .OR. hChildRead == NIL .OR. ;
            !( MskBlobHeader( hChild )[ MSKBLOB_HDR_ID ] == MskBlobHeader( hChildRead )[ MSKBLOB_HDR_ID ] ) .OR. ;
            !MskBlobVerifyAll( hChildRead )
            ? "READER: nested blob", nSeen, "differs"
            nBad++
         ENDIF
         MskBlobClose( hChildRead )
         MskBlobClose( hChild )
      ENDIF
      // Extracted through the reader, the file is the entry.
      IF nSeen == 1
         cOut := cBlob + ".extract.tmp"
         IF !MskBlobExtract( hRead, aRead, cOut ) .OR. !( hb_MemoRead( cOut ) == cAll )
            ? "READER: extract differs"
            nBad++
         ENDIF
         FErase( cOut )
      ENDIF
      // A codeblock that fails is an error of the call, not an empty entry.
      IF Len( cAll ) > 0
         lFail := .T.
         IF MskBlobReadAll( hRead, aRead ) != NIL .OR. MskBlobError( hRead ) == 0 .OR. MskBlobVerify( hRead, aRead )
            ? "READER: a failing codeblock went unnoticed on entry", nSeen
            nBad++
         ENDIF
         lFail := .F.
         IF !MskBlobVerify( hRead, aRead )
            ? "READER: entry", nSeen, "does not read once the codeblock recovers"
            nBad++
         ENDIF
      ENDIF
      aItem := MskBlobFindNext( hBlob )
      aRead := MskBlobFindNext( hRead )
   ENDDO
   IF aItem != NIL .OR. aRead != NIL
      ? "READER: the two handles list a different number of entries"
      nBad++
   ENDIF
   MskBlobFindClose( hBlob )
   MskBlobFindClose( hRead )
   MskBlobClose( hRead )

   // A codeblock that cannot deliver, or a size that lies, opens nothing.
   IF MskBlobOpenReader( {|| NIL }, nSize ) != NIL .OR. ;
      MskBlobOpenReader( {| nOffset, nLen | HB_SYMBOL_UNUSED( nOffset ), Space( nLen - 1 ) }, nSize ) != NIL .OR. ;
      MskBlobOpenReader( bRead, 100 ) != NIL
      ? "READER: a blob that cannot be read was opened"
      nBad++
   ENDIF
   FClose( nFile )

   ? "reader:", hb_ntos( nSeen ), "entries through a codeblock,", hb_ntos( nCalls ), "reads"

   RETURN nBad
