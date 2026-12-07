package cn.lucian.ttzl.workbench;
import java.io.*;
/** Fixture adapter only: the real, frozen GameApkArchive implementation writes
 * this container. Inputs are genuinely signed synthetic APKs, not game data. */
public final class AndroidExportFixture {
    public static void main(String[] args)throws Exception {
        try(OutputStream out=new FileOutputStream(args[2])) {
            GameApkArchive.write(out,new File(args[0]),new File(args[1]));
        }
    }
}
