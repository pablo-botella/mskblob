/*
 * test_hbmskblob.prg — exercises the Harbour wrapper against a blob.
 *   hbmk2 test_hbmskblob.hbp
 *   test_hbmskblob <file.blob> [pattern]
 * Lists the entries — with the mime of those that declare one — streams each
 * one through MskBlobReadBytes and checks the bytes against MskBlobReadAll and
 * the crc32. It also checks the shape of the item array (8 positions, the mime
 * a string), that an array of the older 7-position shape is still accepted,
 * and the names of the resource-type flags. Exit code 0 when all good.
 */
#include "mskblob.ch"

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

   ?
   ? nSeen, "entries,", nMime, "with a mime,", nBad, "bad"
   MskBlobClose( hBlob )
   ErrorLevel( iif( nBad == 0, 0, 1 ) )

   RETURN
